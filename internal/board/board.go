// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// 手順と値は GV-MACTV の実機調査（GV-MACTV 調査メモ）と
// maimainoue/px4_drv の docs/devices/hz2w.md（周期的な処理と閉じる手順）による。

// Package board は ASV5211 系基板の共通部分（warm を開く、ファームウェア送信、
// ASIC のリセット、周期処理、終了）を扱う。機種ごとのフロントエンドの
// 初期化・選局は internal/frontend が受け持つ。
package board

import (
	"fmt"
	"io"
	"sync"
	"time"

	"recasv/internal/asv5211"
	"recasv/internal/profile"

	"github.com/musemugi1980/reccommon/usbfs"
)

// Board は開いた warm の基板。
type Board struct {
	dev     *usbfs.Device
	bridge  *asv5211.Bridge
	Profile *profile.Profile
	// CardAddr は ASIC の I2C アドレス。既定は Profile.CardAddr で、
	// フロントエンドの初期化が確定させることがある（UT100B）。
	CardAddr uint8
	// Tuner はチューナー系統の番号（0 か 1）。2 系統ある機種（HZ2W）でだけ使う。
	Tuner int
	// Sleep は待つ関数（試験で差し替える）。
	Sleep func(time.Duration)
	// Log に書く先があれば、経過を書く。
	Log io.Writer

	keepaliveStop chan struct{}
	keepaliveDone chan struct{}
	keepaliveOnce sync.Once
}

// Bridge は制御転送を送るブリッジ。
func (b *Board) Bridge() *asv5211.Bridge { return b.bridge }

// Device は開いた USB 機器。
func (b *Board) Device() *usbfs.Device { return b.dev }

func (b *Board) sleep(d time.Duration) {
	if b.Sleep != nil {
		b.Sleep(d)
		return
	}
	time.Sleep(d)
}

// OpenWarm は warm の機器ファイルを開き、インターフェースを取って Board を作る。
// まだ基板の起動はしていない。
func OpenWarm(path string, prof *profile.Profile) (*Board, error) {
	dev, err := usbfs.Open(path)
	if err != nil {
		return nil, err
	}
	if err := dev.Claim(0); err != nil {
		dev.Close()
		return nil, err
	}
	return &Board{
		dev: dev, bridge: asv5211.New(dev), Profile: prof,
		CardAddr: prof.CardAddr, Log: io.Discard,
	}, nil
}

// UploadFirmware は cold の機器にファームウェアを送る。
// 送ったあと、機器は数秒で再列挙して warm になる。
// ファームウェアは既知の版でなければ送らない（起動アドレスが要るため）。
func UploadFirmware(path, firmwarePath string) error {
	fw, err := asv5211.ReadFirmware(firmwarePath)
	if err != nil {
		return err
	}
	if !fw.Known {
		return fmt.Errorf("ファームウェア %s は既知の版ではない（SHA-256 %s）。起動アドレスが分からないため送らない", firmwarePath, fw.Digest())
	}
	dev, err := usbfs.Open(path)
	if err != nil {
		return err
	}
	defer dev.Close()
	return asv5211.UploadFirmwareAt(dev, fw.Image, fw.Index)
}

// WaitWarm はプロファイルの warm の機器が現れるのを timeout まで待つ。
func WaitWarm(prof *profile.Profile, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		paths, err := usbfs.Find(prof.WarmID)
		if err != nil {
			return "", err
		}
		if len(paths) > 0 {
			return paths[0], nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("warm の機器（%s）が %s 待っても現れない", prof.WarmID, timeout)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// CustomerInfo は基板の情報（GetCusInfo、要求 0x0c）。
// 位置 +0x00 は ae 36（意味は不明）、+0x02 は USB ID（ビッグエンディアン）、
// +0x06 からメーカー名・製品名・種別の 16 バイト文字列が 3 つ並ぶ。
type CustomerInfo struct {
	Raw       []byte
	VendorID  uint16
	ProductID uint16
	// BoardName は +0x06 からの 3 つの 16 バイトの文字列をつないだもの。
	BoardName string
}

// CustomerInfo は GetCusInfo を読み、軽く解釈して返す。
func (b *Board) CustomerInfo() (*CustomerInfo, error) {
	raw, err := b.bridge.CustomerInfo()
	if err != nil {
		return nil, err
	}
	info := &CustomerInfo{Raw: raw}
	if len(raw) >= 6 {
		info.VendorID = uint16(raw[2])<<8 | uint16(raw[3])
		info.ProductID = uint16(raw[4])<<8 | uint16(raw[5])
	}
	if len(raw) >= 0x36 {
		info.BoardName = string(raw[6:0x36])
	}
	return info, nil
}

// ResetASIC は ASIC のリセットパルスを出し、版を確認する。
// GV-MACTV の実機で確認した手順: GPIO mask 0x11 で ff → 50ms → 00 → 50ms →
// ff → 100ms（bit4 が ASIC のリセット線で Low 有効。FE 電源列が bit4 を
// Low にしているので、このパルスで High に戻ることが応答の条件）、
// 続けて要求 0x23（wValue = ASIC のアドレス）と要求 0x21（wValue 0x0100）。
// 版は reg 0x09 = 0x06。
// FE の初期化が済んでから呼ぶこと（ASIC の応答には FE 電源が要る）。
func (b *Board) ResetASIC() error {
	br := b.bridge
	for _, step := range []struct {
		value uint8
		wait  time.Duration
	}{
		{0xff, 50 * time.Millisecond},
		{0x00, 50 * time.Millisecond},
		{0xff, 100 * time.Millisecond},
	} {
		if err := br.GPIO(0x11, step.value); err != nil {
			return fmt.Errorf("ASIC のリセットパルス: %w", err)
		}
		b.sleep(step.wait)
	}
	// 0x23 と 0x21 は応答が状態バイトだけ（wLength=1）。長く取ると STALL する。
	if _, err := br.Send(asv5211.ReqReq23, uint16(b.CardAddr), 0, 0); err != nil {
		return fmt.Errorf("要求 0x23: %w", err)
	}
	if _, err := br.Send(asv5211.ReqReq21, 0x0100, 0, 0); err != nil {
		return fmt.Errorf("要求 0x21: %w", err)
	}
	v, ok, err := br.RegRead(b.CardAddr, 0x09)
	if err != nil {
		return fmt.Errorf("ASIC の版の読み出し: %w", err)
	}
	if !ok {
		return fmt.Errorf("ASIC の版の読み出しが成功と応答されない")
	}
	if v != 0x06 {
		return fmt.Errorf("ASIC の版は %#02x；0x06 が要る", v)
	}
	return nil
}

// BootHZ2W は GV-MVP/HZ2W の基板を起動する（rechz2w の board.Open と同じ）。
// 起動時の GPIO（主 0xfb/0x07、拡張 0x02/0x0d）、要求 0x17（wValue=2）、
// 両系統の ASIC のリセットと版確認（0x06）まで行い、keepalive を始める。
// CardAddr は選んだチューナーの ASIC（0x4a／0x4c）にする。
func (b *Board) BootHZ2W() error {
	br := b.bridge
	if err := br.GPIO(0xfb, 0x07); err != nil {
		return fmt.Errorf("起動時の GPIO（主）: %w", err)
	}
	if err := br.GPIOEx(0x02, 0x0d); err != nil {
		return fmt.Errorf("起動時の GPIO（拡張）: %w", err)
	}
	if _, err := br.SysCtrlRead(0x0002); err != nil {
		return fmt.Errorf("要求 0x17: %w", err)
	}
	// 解除ラウンドは両方の ASIC にシードを書くため、両系統とも起こす。
	for _, t := range []struct {
		addr, mask uint8
	}{{0x4a, 0x11}, {0x4c, 0x80}} {
		if err := b.resetASICPulse(t.addr, t.mask); err != nil {
			return err
		}
	}
	if b.Tuner == 1 {
		b.CardAddr = 0x4c
	} else {
		b.CardAddr = 0x4a
	}
	b.StartKeepalive()
	return nil
}

// resetASICPulse は HZ2W 式の ASIC リセット（GPIO のパルス＋版確認）。
// 応答が無ければ、主 GPIO を mask 0xd5 で 0→0xff にしてからやり直す
// （前回の閉じる手順の後の再オープンで起きる。rechz2w の実機記録）。
func (b *Board) resetASICPulse(addr, mask uint8) error {
	br := b.bridge
	pulse := func(waits ...time.Duration) {
		for i, v := range []uint8{0xff, 0x00, 0xff} {
			_ = br.GPIO(mask, v)
			if i < len(waits) {
				b.sleep(waits[i])
			}
		}
	}
	pulse(25*time.Millisecond, 25*time.Millisecond, 50*time.Millisecond)
	v, ok, err := br.RegRead(addr, 0x09)
	if err != nil {
		if e := br.GPIO(0xd5, 0x00); e == nil && br.GPIO(0xd5, 0xff) == nil {
			pulse(40*time.Millisecond, 40*time.Millisecond, 40*time.Millisecond)
			v, ok, err = br.RegRead(addr, 0x09)
		}
	}
	if err != nil {
		return fmt.Errorf("ASIC（%#02x）の版の読み出し: %w", addr, err)
	}
	if !ok {
		return fmt.Errorf("ASIC（%#02x）の版の読み出しが成功と応答されない", addr)
	}
	if v != 0x06 {
		return fmt.Errorf("ASIC（%#02x）の版は %#02x；0x06 が要る", addr, v)
	}
	return nil
}

// StartKeepalive は周期的な処理をバックグラウンドで回し始める。
// 437.5 ms ごとに ASIC のレジスタ 0x04 の読み出し、約 6 秒ごとに要求 0x22
// （wValue 0、続けて 1）。止めると約 25 秒で機器が USB から消えるため、
// Board を使っている間は止めてはいけない。
func (b *Board) StartKeepalive() {
	b.keepaliveStop = make(chan struct{})
	b.keepaliveDone = make(chan struct{})
	go func() {
		defer close(b.keepaliveDone)
		cardTick := time.NewTicker(437500 * time.Microsecond)
		defer cardTick.Stop()
		watchdogTick := time.NewTicker(6 * time.Second)
		defer watchdogTick.Stop()
		for {
			select {
			case <-b.keepaliveStop:
				return
			case <-cardTick.C:
				if _, _, err := b.bridge.RegRead(b.CardAddr, 0x04); err != nil {
					fmt.Fprintf(b.Log, "keepalive: ASIC の状態の読み出しに失敗: %v\n", err)
				}
			case <-watchdogTick.C:
				// 要求 0x22 の応答の長さは機種で違う。GV-MACTV の純正ファームは
				// wLength=1（状態バイトだけ）でないと STALL する（実機確認）。
				// ほかは rechz2w で実績のある wLength=2 の形で送る。
				send := b.bridge.Send
				if b.Profile.WatchdogRaw {
					send = b.bridge.RawSend
				}
				if _, err := send(asv5211.ReqWatchdog, 0, 0, 1); err != nil {
					fmt.Fprintf(b.Log, "keepalive: 要求 0x22（wValue 0）に失敗: %v\n", err)
					continue
				}
				if _, err := send(asv5211.ReqWatchdog, 1, 0, 1); err != nil {
					fmt.Fprintf(b.Log, "keepalive: 要求 0x22（wValue 1）に失敗: %v\n", err)
				}
			}
		}
	}()
}

// stopKeepalive は周期的な処理を止める。閉じる手順を送ってから呼ぶこと。
func (b *Board) stopKeepalive() {
	b.keepaliveOnce.Do(func() {
		if b.keepaliveStop != nil {
			close(b.keepaliveStop)
			<-b.keepaliveDone
		}
	})
}

// Close は閉じる手順を送ってから keepalive を止め、機器を閉じる。
// GV-MACTV は HZ2W の閉じる手順（アドレスは自機の ASIC）を送ると、
// keepalive を止めても機器が残ることが実機で確認されている。
// UT100B の基板側の終了（電源断の GPIO）は frontend の Close が受け持つため、
// ここでは keepalive の停止と機器を閉じるだけにする。
func (b *Board) Close() error {
	br := b.bridge
	if b.Profile.Frontend == profile.FrontendMJ110 {
		_ = br.StreamStop(0)
		_ = br.RegWrite(b.CardAddr, 0x80, 0x00)
		_ = br.RegWrite(b.CardAddr, 0x04, 0x00)
		_ = br.RegWrite(b.CardAddr, 0x00, 0x00)
		_, _ = br.Send(asv5211.ReqReq21, 0, 0, 0)
		_ = br.GPIO(0xd4, 0x00)
		_ = br.GPIO(0x08, 0x08)
	}
	if b.Profile.Frontend == profile.FrontendHZ2W {
		// rechz2w の閉じる手順（両系統分）。
		_ = br.StreamStop(0)
		_ = br.StreamStop(1)
		_ = br.RegWrite(0x4c, 0x80, 0x00)
		_, _ = br.Send(asv5211.ReqReq21, 1, 0, 0)
		_ = br.RegWrite(0x4a, 0x80, 0x00)
		_ = br.RegWrite(0x4a, 0x04, 0x00)
		_ = br.RegWrite(0x4a, 0x00, 0x00)
		_, _ = br.Send(asv5211.ReqReq21, 0, 0, 0)
		_ = br.GPIO(0xd4, 0x00)
		_ = br.GPIO(0x08, 0x08)
	}
	b.stopKeepalive()
	if b.dev == nil {
		return nil
	}
	return b.dev.Close()
}

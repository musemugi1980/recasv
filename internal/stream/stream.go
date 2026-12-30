// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// フィルタ経路と開始の手順は GV-MACTV の実機確認（GV-MACTV 調査メモ
// §5、rechz2w の FilterPathStart と同じ形）による。CW 交換の形は rechz2w の
// internal/stream の CWExchanger を土台に、カードへの ECM 送信を
// reccommon/bcas の APDU 組み立てに置き換えたもの。

// Package stream は TS の受信（フィルタ経路、ASIC の DES 除去、
// ECM→CW 交換、MULTI2 解除、統計）を扱う。
package stream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"recasv/internal/asv5211"
	"recasv/internal/board"
	"recasv/internal/card"
	"recasv/internal/ecm"
	"recasv/internal/frontend"

	"github.com/musemugi1980/reccommon/bcas"
)

// FilterPathStart はフィルタ経路でストリームを始める準備をする
// （GV-MACTV の手順）: 表読み（要求 0x04）→ リセット（0x09）→ 150ms →
// インデックス付き書き込み（0x05）×3。このあと要求 0x06 で開始する。
// URB を先に張ってから呼ぶこと。
func FilterPathStart(br *asv5211.Bridge, sleep func(time.Duration)) error {
	if sleep == nil {
		sleep = time.Sleep
	}
	if _, err := br.FilterTableRead(0); err != nil {
		return fmt.Errorf("フィルタの表読み: %w", err)
	}
	if err := br.FilterReset(0, 1); err != nil {
		return fmt.Errorf("フィルタのリセット: %w", err)
	}
	sleep(150 * time.Millisecond)
	for _, w := range []struct {
		reg, value uint8
		index      uint16
	}{
		{0x3f, 0x00, 0x000f},
		{0x41, 0x1f, 0x00ff},
		{0x43, 0x1f, 0x00ff},
	} {
		if _, err := br.FilterWriteIndexed(w.reg, w.value, w.index); err != nil {
			return fmt.Errorf("フィルタの書き込み（%#02x）: %w", w.reg, err)
		}
	}
	return nil
}

// CardECM は内蔵カードへの ECM 送信（CWCard の実装）。
type CardECM struct {
	Reader *card.Reader
}

// ProcessECM は ECM の中身（30B）を APDU（90 34）でカードへ送り、
// CW（16B、奇数鍵が先）を返す。
func (c CardECM) ProcessECM(content []byte) ([16]byte, error) {
	var cw [16]byte
	apdu := make([]byte, 0, len(content)+6)
	apdu = append(apdu, 0x90, 0x34, 0x00, 0x00, byte(len(content)))
	apdu = append(apdu, content...)
	apdu = append(apdu, 0x00)
	resp, err := c.Reader.Transmit(apdu)
	if err != nil {
		return cw, err
	}
	if len(resp) < 2 || resp[len(resp)-2] != 0x90 || resp[len(resp)-1] != 0x00 {
		return cw, fmt.Errorf("ECM の応答の SW が 90 00 ではない（% x）", resp)
	}
	ans, err := bcas.ParseECMResponse(resp)
	if err != nil {
		return cw, err
	}
	if !ans.HasKeys {
		return cw, fmt.Errorf("ECM の応答に鍵が無い（返り値 %#04x）", ans.Code)
	}
	copy(cw[0:8], ans.Odd[:])
	copy(cw[8:16], ans.Even[:])
	return cw, nil
}

// ECMProcessor は ECM（30B）から CW（16B、奇数鍵が先）を得る口。
// CardECM（recfriio 系カード）と card.HZ2WCard（5606B 系）が満たす。
type ECMProcessor interface {
	ProcessECM(content []byte) ([16]byte, error)
}

// CWExchanger は ECM が変わるたびにカードと CW を交換する。
type CWExchanger struct {
	Card ECMProcessor
	// Source は最新の ECM を返す（ecm.Extractor）。
	Source interface {
		Latest() ([]byte, bool)
	}
	// Interval は確認の間隔。0 なら 200ms。
	Interval time.Duration
	// Log に書く先があれば、経過を書く。
	Log io.Writer

	mu      sync.Mutex
	lastECM []byte
	lastCW  [16]byte
	hasCW   bool
}

// LatestCW は最後に受け取った CW を返す。まだ無ければ false。
func (x *CWExchanger) LatestCW() ([16]byte, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.lastCW, x.hasCW
}

// ExchangeNow は、ECM が前回の交換から変わっていれば 1 回だけ同期的に交換する。
func (x *CWExchanger) ExchangeNow() { x.exchangeOnce() }

// Run は ctx が止まるまで ECM→CW の交換を繰り返す。
func (x *CWExchanger) Run(ctx context.Context) {
	interval := x.Interval
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	x.exchangeOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			x.exchangeOnce()
		}
	}
}

func (x *CWExchanger) exchangeOnce() {
	ecmBytes, ok := x.Source.Latest()
	if !ok {
		return
	}
	x.mu.Lock()
	changed := !bytes.Equal(ecmBytes, x.lastECM)
	x.mu.Unlock()
	if !changed {
		return
	}
	cw, err := x.Card.ProcessECM(ecmBytes)
	if err != nil {
		if x.Log != nil {
			fmt.Fprintf(x.Log, "CW 交換に失敗（警告。録画は続ける）: %v\n", err)
		}
		return
	}
	x.mu.Lock()
	x.lastECM = append([]byte(nil), ecmBytes...)
	x.lastCW = cw
	x.hasCW = true
	x.mu.Unlock()
	if x.Log != nil {
		fmt.Fprintf(x.Log, "CW 交換：奇数 %x、偶数 %x\n", cw[:8], cw[8:])
	}
}

// Options は Record の進め方。
type Options struct {
	// NoBCAS が真なら MULTI2 の解除をしない（DES を外しただけの TS を出す）。
	NoBCAS bool
	// Card は内蔵カード（NoBCAS でなければ使う）。Reset 済みのこと。
	Card *card.Reader
	// CardInit は INT（90 30）の応答から読んだ初期値。Card と組で渡す。
	CardInit *bcas.CardInit
	// Log に書く先があれば、経過を書く。
	Log io.Writer
}

// Stats は受信の集計。
type Stats struct {
	Packets          int64
	Bytes            int64
	SyncLosses       int
	TEIErrors        int
	ContinuityErrors int
	Descrambled      int64
}

// Record は TS を受けて out へ書く。ctx が終わるまで続ける。
// 前提: フロントエンドの Init・選局・ロックは済んでいること。
// GV-MACTV ではこの中で PrepareStream → URB → フィルタ経路 → 要求 0x06 の
// 順で始める。UT100B は選局の中で開始まで済んでいる。
func Record(ctx context.Context, b *board.Board, fe frontend.Frontend, out io.Writer, opts Options) (Stats, error) {
	var stats Stats
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	br := b.Bridge()

	if err := fe.PrepareStream(); err != nil {
		return stats, err
	}

	ch, stop, err := b.Device().StartBulkStream(b.Profile.BulkEP, 8, 32768, 32)
	if err != nil {
		return stats, fmt.Errorf("バルク受信の開始: %w", err)
	}
	defer stop()
	defer br.StreamStop(0)

	if !b.Profile.StreamStartInTune {
		if err := FilterPathStart(br, nil); err != nil {
			return stats, err
		}
		if err := br.StreamStart(0); err != nil {
			return stats, fmt.Errorf("要求 0x06（開始）: %w", err)
		}
	}

	// ECM→CW 交換と MULTI2 の用意。
	var decryptor *Multi2Decryptor
	var extractor *ecm.Extractor
	if !opts.NoBCAS && opts.Card != nil && opts.CardInit != nil {
		extractor = ecm.New()
		extractor.Log = log
		exchanger := &CWExchanger{
			Card:   CardECM{Reader: opts.Card},
			Source: extractor,
			Log:    log,
		}
		decryptor = NewMulti2Decryptor(opts.CardInit.SystemKey[:], opts.CardInit.CBCInit[:], exchanger.LatestCW)
		decryptor.Log = log
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go exchanger.Run(runCtx)
	}

	cipher := NewStreamCipher()
	pktz := &packetizer{}
	lastCC := map[uint16]int{}
	packet := make([]byte, PacketSize)

	handle := func(raw []byte) error {
		copy(packet, raw)
		cipher.DecryptPacket(packet, packet)
		stats.Packets++
		stats.Bytes += PacketSize
		if packet[1]&0x80 != 0 {
			stats.TEIErrors++
		}
		pid := uint16(packet[1]&0x1f)<<8 | uint16(packet[2])
		afc := (packet[3] >> 4) & 0x03
		if afc == 1 || afc == 3 {
			cc := int(packet[3] & 0x0f)
			if last, ok := lastCC[pid]; ok && cc != (last+1)&0x0f && cc != last {
				stats.ContinuityErrors++
			}
			lastCC[pid] = cc
		}
		if extractor != nil {
			extractor.Feed(packet)
		}
		if decryptor != nil && decryptor.DecryptPacket(packet) {
			stats.Descrambled++
		}
		_, err := out.Write(packet)
		return err
	}

	for {
		select {
		case <-ctx.Done():
			return stats, nil
		case chunk, ok := <-ch:
			if !ok {
				return stats, nil
			}
			packets, lost := pktz.feed(chunk)
			stats.SyncLosses += lost
			for _, p := range packets {
				if err := handle(p); err != nil {
					return stats, fmt.Errorf("TS の書き出し: %w", err)
				}
			}
		}
	}
}

// packetizer はバイト列を 188 バイトの TS パケットに切り分ける。
// 同期（0x47）が外れたら探し直し、外れた回数を数える。
type packetizer struct {
	buf []byte
}

func (p *packetizer) feed(chunk []byte) ([][]byte, int) {
	p.buf = append(p.buf, chunk...)
	var out [][]byte
	lost := 0
	for {
		if len(p.buf) < PacketSize {
			return out, lost
		}
		if p.buf[0] != 0x47 {
			// 次の同期バイトまで捨てる。
			i := bytes.IndexByte(p.buf, 0x47)
			if i < 0 {
				p.buf = p.buf[:0]
				return out, lost
			}
			p.buf = p.buf[i:]
			lost++
			continue
		}
		pkt := make([]byte, PacketSize)
		copy(pkt, p.buf[:PacketSize])
		out = append(out, pkt)
		p.buf = p.buf[PacketSize:]
	}
}

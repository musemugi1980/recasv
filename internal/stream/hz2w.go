// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// HZ2W の録画の進め方は rechz2w の cmd/rechz2w の runRecord
// （2026-12-01 に実機確認済み）を recasv の形に写したもの。
// ベンダーの順序: 解除ラウンド → 選局 → バルク受信の開始 → フィルタ経路 →
// 要求 0x06 → ロック待ち（待ちのあいだの受信は捨てない）→ INT → CW 交換 →
// 本受信。フィルタ経路より前に URB を張っていないと TS が流れないこと、
// 最初の CW が来る前のパケットを書き出すと PES が壊れることが、
// rechz2w の実機試行で確かめられている。

package stream

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"recasv/internal/board"
	"recasv/internal/card"
	"recasv/internal/ecm"
	"recasv/internal/frontend"
)

// HZ2WOptions は RecordHZ2W の進め方。
type HZ2WOptions struct {
	// Seed は解除ラウンドで書くシード（LookupSeed で得る）。
	Seed Seed
	// Card は電源投入とセッション確立（IFS・カード情報）まで済んだカード。
	// nil なら CW 交換も MULTI2 もしない。
	Card *card.HZ2WCard
	// NoBCAS が真なら INT を送らず MULTI2 の解除をしない。
	NoBCAS bool
	// Log に書く先があれば、経過を書く。
	Log io.Writer
}

// drainWhile は fn が動いているあいだ chunks を読み続けてため、
// fn が終わったときにためたチャンクと fn のエラーを返す。
// fn の終了後は、すでにチャネルに並んでいる分も拾ってから返す
// （rechz2w の DrainWhile と同じ）。返したあとは chunks を読むのは
// 呼び出し側だけになる。
func drainWhile(chunks <-chan []byte, fn func() error) ([][]byte, error) {
	stop := make(chan struct{})
	done := make(chan struct{})
	var mu sync.Mutex
	var collected [][]byte
	go func() {
		defer close(done)
		for {
			select {
			case chunk, ok := <-chunks:
				if !ok {
					return
				}
				mu.Lock()
				collected = append(collected, chunk)
				mu.Unlock()
			case <-stop:
				for {
					select {
					case chunk, ok := <-chunks:
						if !ok {
							return
						}
						mu.Lock()
						collected = append(collected, chunk)
						mu.Unlock()
					default:
						return
					}
				}
			}
		}
	}()
	err := fn()
	close(stop)
	<-done
	mu.Lock()
	defer mu.Unlock()
	return collected, err
}

// RecordHZ2W は HZ2W の TS を受けて out へ書く。ctx が終わるまで続ける。
// 前提: 基板の起動（BootHZ2W）とフロントエンドの Init、カードの電源投入は
// 済んでいること。選局はベンダーの順序（解除のあと）のため、この中で行う。
func RecordHZ2W(ctx context.Context, b *board.Board, fe *frontend.HZ2W, starter *Starter, freqKHz int, out io.Writer, opts HZ2WOptions) (Stats, error) {
	var stats Stats
	log := opts.Log
	if log == nil {
		log = io.Discard
	}

	// 解除ラウンド（選局の前）。
	if err := starter.Unlock(opts.Seed); err != nil {
		return stats, fmt.Errorf("解除ラウンド: %w", err)
	}
	// 選局だけをする。ロック待ちはフィルタ経路のあと。
	if err := fe.Tune(freqKHz); err != nil {
		return stats, fmt.Errorf("選局: %w", err)
	}
	// バルク受信をフィルタ経路の前に始めておく（URB を投げておく）。
	chunks, stop, err := b.Device().StartBulkStream(fe.BulkEP(), 8, 4096, 32)
	if err != nil {
		return stats, fmt.Errorf("バルク受信の開始: %w", err)
	}
	defer stop()
	// フィルタ経路（選局のあと、ロック待ちの前）。
	if err := starter.FilterPathStart(); err != nil {
		return stats, err
	}
	defer starter.Stop()
	if err := starter.ConfirmStart(); err != nil {
		fmt.Fprintf(log, "要求 0x06 に失敗（警告。録画は続ける）: %v\n", err)
	}

	// DES の用意。シード c（観測シード）は DES 鍵が未確定のため外さない。
	var cipher *StreamCipher
	if opts.Seed.HasDES() {
		cipher = NewStreamCipherWithKeys(opts.Seed.Whitening, opts.Seed.KeyHead, opts.Seed.KeyTail)
	} else {
		fmt.Fprintf(log, "シード %s は DES 鍵が未確定のため、DES 復号なし（生のまま）で録画する。\n", opts.Seed.Name)
	}

	extractor := ecm.New()
	extractor.Log = log

	// ロック待ち。待ちのあいだに届いたチャンクは捨てずにためる。
	pre, err := drainWhile(chunks, func() error {
		return fe.WaitLock(30 * time.Second)
	})
	if err != nil {
		return stats, fmt.Errorf("ロック待ち: %w", err)
	}
	if cnr, err := fe.CNR(); err == nil {
		fmt.Fprintf(log, "ロックした（C/N %.1f dB、%d kHz）\n", cnr, freqKHz)
	}

	// pre のチャンクをパケットに切り分け、DES を外して ECM を先に見つける。
	// パケット自体は、MULTI2 の用意ができてから本受信の先頭として流す。
	pktz := &packetizer{}
	var prePackets [][]byte
	for _, chunk := range pre {
		packets, lost := pktz.feed(chunk)
		stats.SyncLosses += lost
		for _, p := range packets {
			if cipher != nil {
				cp := make([]byte, PacketSize)
				cipher.DecryptPacket(cp, p)
				p = cp
			}
			extractor.Feed(p)
			prePackets = append(prePackets, p)
		}
	}
	if len(prePackets) > 0 {
		_, ecmFound := extractor.Latest()
		fmt.Fprintf(log, "ロック待ちのあいだの pre パケット：%d 個。ECM は%s。\n",
			len(prePackets), map[bool]string{true: "見つかった", false: "見つからなかった"}[ecmFound])
	}

	// INT（90 30）でシステム鍵と CBC 初期値を取る。失敗しても警告だけで、
	// MULTI2 なしで録画を続ける。
	var decryptor *Multi2Decryptor
	var exchanger *CWExchanger
	if opts.Card != nil && !opts.NoBCAS {
		info, err := opts.Card.GetSystemKey()
		if err != nil {
			fmt.Fprintf(log, "INT（90 30）に失敗（警告。MULTI2 復号なしで録画する）: %v\n", err)
		} else {
			fmt.Fprintf(log, "INT: システム鍵と CBC 初期値を取った（カード ID %012x）。\n", info.CardID)
			exchanger = &CWExchanger{Card: opts.Card, Source: extractor, Log: log}
			decryptor = NewMulti2Decryptor(info.SystemKey[:], info.InitCBC[:], exchanger.LatestCW)
			decryptor.Log = log
			exchanger.ExchangeNow()
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			go exchanger.Run(runCtx)
		}
	}

	// 最初の CW が来るまでは書き出さない（スクランブルされたまま PES に
	// 混ざると復号できなくなる）。5 秒たっても来なければ書き出しを始める。
	captureStart := time.Now()
	ready := func() bool {
		if decryptor == nil || cipher == nil {
			return true
		}
		_, ok := exchanger.LatestCW()
		return ok || time.Since(captureStart) > 5*time.Second
	}
	dropped := 0

	lastCC := map[uint16]int{}
	packet := make([]byte, PacketSize)
	handle := func(raw []byte, alreadyDecrypted bool) error {
		copy(packet, raw)
		if !alreadyDecrypted && cipher != nil {
			cipher.DecryptPacket(packet, packet)
		}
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
		extractor.Feed(packet)
		if decryptor != nil && decryptor.DecryptPacket(packet) {
			stats.Descrambled++
		}
		if !ready() {
			dropped++
			return nil
		}
		_, err := out.Write(packet)
		return err
	}
	for _, p := range prePackets {
		if err := handle(p, true); err != nil {
			return stats, fmt.Errorf("TS の書き出し: %w", err)
		}
	}

	for {
		select {
		case <-ctx.Done():
			if dropped > 0 {
				fmt.Fprintf(log, "最初の CW が来る前の %d パケットは書き出さなかった。\n", dropped)
			}
			return stats, nil
		case chunk, ok := <-chunks:
			if !ok {
				if dropped > 0 {
					fmt.Fprintf(log, "最初の CW が来る前の %d パケットは書き出さなかった。\n", dropped)
				}
				return stats, nil
			}
			packets, lost := pktz.feed(chunk)
			stats.SyncLosses += lost
			for _, p := range packets {
				if err := handle(p, false); err != nil {
					return stats, fmt.Errorf("TS の書き出し: %w", err)
				}
			}
		}
	}
}

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// このファイルは rechz2w の internal/stream のシードと Starter
// （解除ラウンド／フィルタ経路）を recasv に写したもの。
// 手順と値の根拠は rechz2w 側の注釈と
// HZ2W のドライバ解析（UNLOCK_ANALYSIS.md、
// MTV_START_CAPTURE_ANALYSIS.md）による。

package stream

import (
	"fmt"
	"io"
	"time"

	"recasv/internal/asv5211"
	"recasv/internal/seed"
	"recasv/internal/tenbyte"
)

// 既知のシード。16 バイト。
var (
	// CoaxSeed は coax（UT100B）の既知のシード。
	// I-O DATA のドライバーの解除関数も、同じ 16 バイトのシードを
	// ASIE5606 のレジスタ 0x10〜0x1f に書く（UNLOCK_ANALYSIS.md）。
	// 本物のシードは 2026-11-30 の USB キャプチャで観測され、
	// SeedC として追加した。この coax シードが HZ2W で効くかは未検証。
	CoaxSeed = [16]byte{0x00, 0x00, 0x08, 0x00, 0x00, 0x01, 0xc0, 0x04, 0x00, 0x00, 0xc0, 0xa6, 0x00, 0x00, 0x01, 0x00}
	// ZeroSeed は全部 0 のシード。recfriio が UT100B で検証した組。
	ZeroSeed = [16]byte{}
)

// Seed は、ストリーム開始で使うシードの候補。
type Seed struct {
	Name      string
	Seed      [16]byte
	Whitening [8]byte
	KeyHead   []byte
	KeyTail   []byte
	// PlainZeroFirst が真なら、ガード付きでシードを書く前に、
	// 平文の書き込みでレジスタ 0x10〜0x1f に 0 を書く。
	PlainZeroFirst bool
}

// SeedA は coax のシード（確信度：中）。
func SeedA() Seed {
	return Seed{
		Name:           "a",
		Seed:           CoaxSeed,
		Whitening:      [8]byte{},
		KeyHead:        []byte{0x0c, 0xac, 0x70, 0xe0, 0x0c, 0x68, 0x30, 0xa0},
		KeyTail:        []byte{0xac, 0x04, 0x90, 0x84, 0x80, 0x04, 0x80, 0xc0},
		PlainZeroFirst: true,
	}
}

// SeedB は全部 0 のシード（確信度：低〜中）。
func SeedB() Seed {
	return Seed{
		Name:      "b",
		Seed:      ZeroSeed,
		Whitening: [8]byte{0x00, 0x00, 0xb1, 0xf2, 0x00, 0x04, 0xf2, 0x04},
		KeyHead:   []byte{0xbc, 0x8c, 0x73, 0xe9, 0x0e, 0x68, 0x31, 0x23},
		KeyTail:   []byte{0xec, 0x15, 0x80, 0x01, 0x80, 0x7f, 0x80, 0x80},
		// recfriio は平文の 0 書きはしていない（UT100B では要らない）。
		PlainZeroFirst: false,
	}
}

// SeedC は観測シード（mAgicTV 起動時の USB キャプチャで観測された 16B）。
// 両チューナーで同一で、セッション不変の定数。
// 計算式（table2:1＋input2=01..10＋tgt39=00000000000003ff）の結果と
// 完全一致することが、キャプチャの解析で確かめられている
// （MTV_START_CAPTURE_ANALYSIS.md §4）。
// DES 鍵の導出関数は無いため、whitening と鍵は未確定（空）。
// --seed c は DES 復号なし（生のまま）で録画する。
func SeedC() Seed {
	return Seed{
		Name:           "c",
		Seed:           seed.ObservedSeed,
		PlainZeroFirst: false,
	}
}

// HasDES は、DES の whitening と鍵がそろっているかを返す。
// 観測シード c のように、鍵の導出が未確定のシードは false。
func (s Seed) HasDES() bool {
	return len(s.KeyHead) == 8 && len(s.KeyTail) == 8
}

// LookupSeed は、--seed の値（"a"・"b"・"c"）から Seed を返す。
func LookupSeed(name string) (Seed, error) {
	switch name {
	case "a":
		return SeedA(), nil
	case "b":
		return SeedB(), nil
	case "c":
		return SeedC(), nil
	default:
		return Seed{}, fmt.Errorf("--seed は a、b、c（%q）", name)
	}
}

// Starter はストリーム開始の手順を持つ。
type Starter struct {
	bridge *asv5211.Bridge
	// Addr は ASIE5606 の I2C アドレス。
	Addr byte
	// Channel は TS のチャンネル番号（チューナー番号と同じ）。
	Channel uint8
	// Reg05 はレジスタ 0x05 に書く値（既定 0xa0。0x80・0x20 も選べる）。
	Reg05 byte
	// SkipDES が真なら、DES の復号をしない（生のまま出す）。
	SkipDES bool
	// CardAddrs は解除ラウンドでシードを書く ASIE5606 の I2C アドレスの列
	// （ベンダーの順序：1 系統目 0x4a、2 系統目 0x4c）。
	// 空なら Addr だけを使う（1 系統だけの解除）。
	CardAddrs []byte

	// Sleep は待つ関数（試験で差し替える）。
	Sleep func(time.Duration)
	// Log に書く先があれば、経過を書く。
	Log io.Writer
}

// NewStarter は Starter を作る。
func NewStarter(bridge *asv5211.Bridge, addr byte) *Starter {
	return &Starter{bridge: bridge, Addr: addr, Reg05: 0xa0, Log: io.Discard}
}

func (s *Starter) sleep(d time.Duration) {
	if s.Sleep != nil {
		s.Sleep(d)
		return
	}
	time.Sleep(d)
}

// writeSeedTo はシードを、addr の ASIE5606 のレジスタ 0x10〜0x1f に書く。
// 候補 1 の (1) にあたる平文の 0 書き（0x10〜0x1f へ 0 を 16 バイト）を
// 先に行ってから、ガード付きの書き込みでシードを書く。
func (s *Starter) writeSeedTo(addr byte, seed Seed) error {
	if seed.PlainZeroFirst {
		zero := make([]byte, 16)
		if err := s.bridge.RegWriteMulti(addr, 0x10, zero); err != nil {
			return fmt.Errorf("シードの平文の 0 書き（0x%02x）: %w", addr, err)
		}
	}
	// ガード付きで、1 バイトずつ書く。
	for i, b := range seed.Seed {
		if err := s.bridge.GuardedWrite(addr, 0x10+byte(i), []byte{b}); err != nil {
			return fmt.Errorf("シードのガード付き書き込み（0x%02x、%d バイト目）: %w", addr, i, err)
		}
	}
	return nil
}

// 解除ラウンドで送るコマンドブロック（ワイヤ形式のまま。ログの値）。
// ビットを反転すると T=1 のブロックになる（IFS 要求・カード情報・90 30 コマンド）。
// card.BuildT1Frame の試験で、書き込み値との対応は確認済み。
var (
	// unlockCmdIFS は設定 5B 呼び出し（IFS 要求、00 c1 01 fe 3e の書き込み値）。
	unlockCmdIFS = []byte{0x00, 0x83, 0x80, 0x7f, 0x7c}
	// unlockCmdCardInfo は設定 9B 呼び出し（カード情報の問い合わせ、00 00 05 90 32 00 00 00 a7 の書き込み値）。
	unlockCmdCardInfo = []byte{0x00, 0x00, 0xa0, 0x09, 0x4c, 0x00, 0x00, 0x00, 0xe5}
	// unlockCmdFinal は解除ラウンド末尾の 9B 呼び出し（00 40 05 90 30 00 00 00 e5 の書き込み値）。
	unlockCmdFinal = []byte{0x00, 0x02, 0xa0, 0x09, 0x0c, 0x00, 0x00, 0x00, 0xa7}
)

// cardCommand は設定呼び出し（0x1e1e7 相当のブロック書き込み）を 1 回送る。
// 0x00=0x0c を先に書き、ブロックを書き、100ms 待つ（ログの順序）。
func (s *Starter) cardCommand(addr byte, wire []byte) error {
	if err := s.bridge.GuardedWrite(addr, 0x00, []byte{0x0c}); err != nil {
		return fmt.Errorf("設定呼び出しのレジスタ 0x00 = 0x0c（0x%02x）: %w", addr, err)
	}
	if err := s.bridge.BlockWrite(addr, wire); err != nil {
		return fmt.Errorf("設定呼び出し（0x%02x）: %w", addr, err)
	}
	// 0x1e1e7 の末尾のスリープ。
	s.sleep(100 * time.Millisecond)
	return nil
}

// tunerProbe はチューナー直接 I2C の交換（[0xc0, 0x00] 書き＋0x19 で 4B 読み、
// そのあと読み値から計算した [0xc0, 0x10, w0..w7] の 10B 書き込み）。
// ベンダー (mtvManager.exe FUN_00510920) の生成規則による
// （TEN_BYTE_WRITE_ANALYSIS.md §3）。
// addr は、どの IC の番かを示すためのもの（探査のバイト列は両チューナーで同じ）。
func (s *Starter) tunerProbe(addr byte) error {
	v, err := s.bridge.RawI2CWriteRead(0xf0, []byte{0xc0, 0x00}, 4)
	if err != nil {
		return fmt.Errorf("チューナー直接 I2C の確認（0x%02x）: %w", addr, err)
	}
	var r [4]byte
	copy(r[:], v)
	payload := tenbyte.Payload(r)
	fmt.Fprintf(s.Log, "チューナー直接 I2C の読み値（0x%02x）：% x → 10B 書き込み：% x\n", addr, v, payload)
	if err := s.bridge.I2CWrite(0xf0, append([]byte{0xc0, 0x10}, payload[:]...)); err != nil {
		return fmt.Errorf("チューナー直接 I2C の 10B 書き込み（0x%02x）: %w", addr, err)
	}
	return nil
}

// Unlock はベンダーの解除ラウンド（MTV_START_CAPTURE_ANALYSIS.md §7.2(d)）を再現する。
// 順序：設定 5B 呼び出し → 設定 9B 呼び出し → 各 IC について
// シード書き込み → reg 0x05 → チューナー直接 I2C の交換（読み＋10B 書き込み） →
// 末尾の 9B 呼び出し。
// 設定呼び出し（5B/9B）と末尾の 9B は、B-CAS スロットのある 1 系統目
// （CardAddrs の先頭、ログでは 0x4a）にだけ送る。ログでは 2 系統目には
// 設定呼び出しが無い：キャプチャ全体で 0x4c へのガード付き書き込みは
// シード 16 回（126.074–126.099s）だけで、設定バッチは一度も無い。
// ベンダーの順序では、この解除ラウンドは選局より前に行う（125s、選局は 174s）。
// record は Unlock を選局の前に、フィルタ経路を選局のあと・ロック待ちの前に呼ぶ
// （Start はその両方をまとめたもの）。
func (s *Starter) Unlock(seed Seed) error {
	addrs := s.CardAddrs
	if len(addrs) == 0 {
		addrs = []byte{s.Addr}
	}
	slot := addrs[0]
	if err := s.cardCommand(slot, unlockCmdIFS); err != nil {
		return fmt.Errorf("設定 5B 呼び出し: %w", err)
	}
	if err := s.cardCommand(slot, unlockCmdCardInfo); err != nil {
		return fmt.Errorf("設定 9B 呼び出し: %w", err)
	}
	for _, addr := range addrs {
		if err := s.writeSeedTo(addr, seed); err != nil {
			return err
		}
		if err := s.bridge.RegWrite(addr, 0x05, s.Reg05); err != nil {
			return fmt.Errorf("レジスタ 0x05（0x%02x）: %w", addr, err)
		}
		if err := s.tunerProbe(addr); err != nil {
			return err
		}
	}
	if err := s.cardCommand(slot, unlockCmdFinal); err != nil {
		return fmt.Errorf("末尾の 9B 呼び出し: %w", err)
	}
	return nil
}

// FilterPathStart はベンダーのフィルタ経路でのストリーム開始手順（選局のあと、ロック待ちの前）。
// 0x06 はここでは送らない。呼び出し側がこの直後に ConfirmStart で 1 回送る。
//
// 手順（MTV_START_CAPTURE_ANALYSIS.md §6・§7.2(b)）：
//  1. フィルタ表の読み出し（0x04、66B）。
//  2. フィルタのリセット（0x09、wValue=0x0101）。
//  3. 約 150ms 待つ。
//  4. フィルタの書き込み（0x05）×3。
func (s *Starter) FilterPathStart() error {
	table, err := s.bridge.FilterTableRead(int(s.Channel))
	if err != nil {
		return fmt.Errorf("フィルタ表の読み出し（0x04）: %w", err)
	}
	if len(table) > 0 {
		fmt.Fprintf(s.Log, "フィルタ表：%d バイト（末尾 %#02x）\n", len(table), table[len(table)-1])
	}
	if err := s.bridge.FilterReset(s.Channel, 1); err != nil {
		return fmt.Errorf("フィルタのリセット（0x09）: %w", err)
	}
	s.sleep(150 * time.Millisecond)
	// レジスタの 0x80 ビットはチャンネル 1（チューナー1 のログの値がそのまま出る）。
	// チューナー0 のレジスタ（0x3f/0x41/0x43）は、0x80 ビットを外した推論。
	// wIndex の意味は未確定（§8.5）。値はログのまま再現する。
	for _, w := range []struct {
		reg, value uint8
		index      uint16
	}{
		{0x3f, 0x00, 0x000f},
		{0x41, 0x1f, 0x00ff},
		{0x43, 0x1f, 0x00ff},
	} {
		reg := w.reg
		if s.Channel == 1 {
			reg |= 0x80
		}
		if _, err := s.bridge.FilterWriteIndexed(reg, w.value, w.index); err != nil {
			return fmt.Errorf("フィルタの書き込み（0x05、reg %#02x）: %w", reg, err)
		}
	}
	return nil
}

// Start はストリーム開始の手順を実行する。実機未検証の実験的機能である。
// Unlock（解除ラウンド）→ FilterPathStart（フィルタ経路）の順。
// ベンダーの順序では、解除ラウンドは選局より前に行い、フィルタ経路は
// 選局のあと・ロック待ちの前に行うため、record では Start を使わず、
// Unlock・選局・FilterPathStart・ロック待ちを別々に呼ぶ
// （cmd/rechz2w/main.go の runRecord 参照）。
// TrySeeds も Start を使わず、選局フック（tune 引数）で解除とフィルタ経路の
// あいだに選局を、ロック待ちフック（waitLock 引数）でフィルタ経路のあとに
// ロック待ちを挟む。
//
// 要求 0x06 は Start では送らない。record では FilterPathStart の直後に
// ConfirmStart で 1 回送る（初回 BULK を受け取ったことがないため、
// 初回 BULK のあとのフックだけでは 0x06 が一度も送られなかった）。
func (s *Starter) Start(seed Seed) error {
	if err := s.Unlock(seed); err != nil {
		return err
	}
	if err := s.FilterPathStart(); err != nil {
		return err
	}
	fmt.Fprintf(s.Log, "ストリーム開始（シード %s、レジスタ 0x05=%#02x）。実機未検証の実験的機能。\n", seed.Name, s.Reg05)
	return nil
}

// ConfirmStart は要求 0x06（開始後の状態読み）を送る。
// ベンダーでは初回 BULK（51B）の後に送っているが、rechz2w は初回 BULK を
// 受け取ったことがなく、初回チャンクのフックだけでは 0x06 が一度も
// 送られなかったため、record ではフィルタ経路の直後に 1 回送る。
func (s *Starter) ConfirmStart() error {
	if err := s.bridge.StreamStart(s.Channel); err != nil {
		return fmt.Errorf("要求 0x06: %w", err)
	}
	fmt.Fprintln(s.Log, "要求 0x06 を送った（フィルタ経路の直後の状態読み）。")
	return nil
}

// ObserveCommandBlock は 40B コマンドブロックの観測用フック。
// data（40B、ワイヤ形式）を 0x1e1e7 相当で書き、末尾に 0x3a=0x00・
// 0x00=0x0c を書いてから応答を読み返し、書き込み値と応答値をログに残す。
// 可変部 29B の生成規則が未確定のため、能動的な周期書き込みは行わない。
// record の流れからは呼ばない。将来の手動の観測用に残す。
func (s *Starter) ObserveCommandBlock(data []byte) ([]byte, error) {
	fmt.Fprintf(s.Log, "コマンドブロックの書き込み：% x\n", data)
	if err := s.bridge.BlockWrite(s.Addr, data); err != nil {
		return nil, fmt.Errorf("コマンドブロックの書き込み: %w", err)
	}
	s.sleep(100 * time.Millisecond)
	if err := s.bridge.GuardedWrite(s.Addr, 0x3a, []byte{0x00}); err != nil {
		return nil, fmt.Errorf("コマンドブロックのレジスタ 0x3a: %w", err)
	}
	if err := s.bridge.GuardedWrite(s.Addr, 0x00, []byte{0x0c}); err != nil {
		return nil, fmt.Errorf("コマンドブロックのレジスタ 0x00 = 0x0c: %w", err)
	}
	resp, err := s.bridge.ReadResponse(s.Addr, 29)
	if err != nil {
		return nil, fmt.Errorf("コマンドブロックの応答の読み返し: %w", err)
	}
	fmt.Fprintf(s.Log, "コマンドブロックの応答：% x\n", resp)
	return resp, nil
}

// Stop はストリームを止める（要求 0x07）。
func (s *Starter) Stop() error {
	return s.bridge.StreamStop(s.Channel)
}

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// このファイルは rechz2w の internal/frontend（HZ2W で実機確認済みの手順）を
// recasv の Frontend インターフェースに合わせて写したもの。手順と値の根拠は
// maimainoue/px4_drv の docs/devices/hz2w.md、waya0125/recgvmvp の
// internal/sonylj（MIT）、mAgicTV 起動時の USB キャプチャの解析による。

package frontend

import (
	"fmt"
	"time"

	"recasv/internal/tenbyte"
)

// 生 I2C の論理ターゲット。HZ2W の復調器・チューナー・電源チップは
// すべてこの経由で届く（復調器レジスタへの通常の経路 0x02 では見えない）。
const rawI2CTargetHZ2W = 0xf0

// hz2wTunerAddr はチューナーの I2C アドレス（復調器レジスタ 0xfe の中継の先）。
const hz2wTunerAddr = 0xc0

// hz2wPowerChip は電源チップの生 I2C アドレス。[0x80, 0x05, 値, 0x00] を書く。
const hz2wPowerChip = 0x80

// hz2wDemodInit は復調器の初期化表（ベンダーの BDA ドライバーが open 時に
// 書く値の記録による）。
var hz2wDemodInit = [][2]uint8{
	{0x03, 0x80}, {0x09, 0x10}, {0x11, 0x26}, {0x12, 0x0c}, {0x13, 0x2b},
	{0x14, 0x40}, {0x16, 0x00}, {0x1c, 0x3a}, {0x1d, 0xa0}, {0x1e, 0xa8},
	{0x1f, 0xa8}, {0x30, 0x00}, {0x31, 0x0d}, {0x32, 0x79}, {0x34, 0x0f},
	{0x38, 0x00}, {0x39, 0x94}, {0x3a, 0x20}, {0x3b, 0x21}, {0x3c, 0x3f},
	{0x71, 0x00}, {0x75, 0x22}, {0x76, 0x08}, {0x77, 0x01}, {0x7d, 0x08},
	{0xef, 0x01},
}

// hz2wTunerInit はチューナーの初期化表。同じ記録による。
var hz2wTunerInit = [][2]uint8{
	{0x2c, 0x34}, {0x4d, 0x40}, {0x7f, 0x02}, {0x9a, 0x52}, {0x48, 0x5a},
	{0x76, 0x1a}, {0x6a, 0x48}, {0x64, 0x28}, {0x66, 0xe6}, {0x35, 0x0e},
	{0x7e, 0x01}, {0x0b, 0x44}, {0x0c, 0x00}, {0x10, 0x00}, {0x12, 0xca},
	{0x16, 0x90}, {0x32, 0x36}, {0xd8, 0x18}, {0x05, 0x01},
}

// HZ2W は GV-MVP/HZ2W のフロントエンド 1 系統。
// チューナー 0 は復調 0x30／ASIC 0x4a、チューナー 1 は復調 0x34／ASIC 0x4c。
type HZ2W struct {
	env
	demodAddr uint8
	cardAddr  uint8
	// Tuner は系統の番号（0 か 1）。
	Tuner int
}

// DemodAddr は復調器の I2C アドレス。
func (f *HZ2W) DemodAddr() uint8 { return f.demodAddr }

// CardAddr は ASIC の I2C アドレス。
func (f *HZ2W) CardAddr() uint8 { return f.cardAddr }

// BulkEP は TS のバルク IN エンドポイント（0x81 + 系統番号）。
func (f *HZ2W) BulkEP() uint8 { return 0x81 + uint8(f.Tuner) }

func (f *HZ2W) demodWrite(reg, value uint8) error {
	return f.br.I2CWrite(rawI2CTargetHZ2W, []byte{f.demodAddr, reg, value})
}

func (f *HZ2W) demodRead(reg uint8, n int) ([]byte, error) {
	return f.br.RawI2CWriteRead(rawI2CTargetHZ2W, []byte{f.demodAddr, reg}, n)
}

func (f *HZ2W) tunerWrite(reg, value uint8) error {
	return f.br.I2CWrite(rawI2CTargetHZ2W, []byte{f.demodAddr, 0xfe, hz2wTunerAddr, reg, value})
}

func (f *HZ2W) powerChip(value uint8) error {
	return f.br.I2CWrite(rawI2CTargetHZ2W, []byte{hz2wPowerChip, 0x05, value, 0x00})
}

// Init は復調器とチューナーを初期化する（ベンダーの open 時の手順）。
// チューナー 1 のときは、ベンダーの順序に合わせて 0x30 側も先に初期化する。
func (f *HZ2W) Init() error {
	if f.demodAddr == 0x34 {
		sibling := &HZ2W{env: f.env, demodAddr: 0x30, cardAddr: 0x4a, Tuner: 0}
		if err := sibling.initTables(); err != nil {
			return err
		}
	}
	return f.initTables()
}

func (f *HZ2W) initTables() error {
	w := func(b ...byte) error { return f.br.I2CWrite(rawI2CTargetHZ2W, b) }
	if err := f.powerChip(0x03); err != nil {
		return fmt.Errorf("電源（0x80）: %w", err)
	}
	f.sleep(110 * time.Millisecond)
	if err := w(f.demodAddr, 0xfe, hz2wTunerAddr, 0xff); err != nil {
		return fmt.Errorf("チューナーの選択: %w", err)
	}
	for _, kv := range hz2wDemodInit {
		if err := f.demodWrite(kv[0], kv[1]); err != nil {
			return fmt.Errorf("復調器初期化（0x%02x）: %w", kv[0], err)
		}
	}
	if err := w(f.demodAddr, 0xfe, hz2wTunerAddr, 0xff); err != nil {
		return fmt.Errorf("チューナーの選択: %w", err)
	}
	for _, kv := range hz2wTunerInit {
		if err := f.tunerWrite(kv[0], kv[1]); err != nil {
			return fmt.Errorf("チューナー初期化（0x%02x）: %w", kv[0], err)
		}
	}
	// 初期化の最後の 0x1c は系統で違う（0x30 は 0x2a、0x34 は 0x3a）。
	init1C := byte(0x2a)
	if f.demodAddr == 0x34 {
		init1C = 0x3a
	}
	if err := f.demodWrite(0x1c, init1C); err != nil {
		return err
	}
	if err := f.tunerWrite(0x10, 0x40); err != nil {
		return err
	}
	// 0x34 はベンダーが初期化表を 2 回実行している。1 回だけだとロックしない。
	if f.demodAddr == 0x34 {
		for _, kv := range hz2wDemodInit {
			if err := f.demodWrite(kv[0], kv[1]); err != nil {
				return fmt.Errorf("復調器再初期化（0x%02x）: %w", kv[0], err)
			}
		}
	}
	if err := f.powerChip(0x00); err != nil {
		return fmt.Errorf("電源（0x80）を戻す: %w", err)
	}
	return nil
}

// reinitDemod は復調器初期化表をもう一度実行する（チューナー 1 の選局直前用。
// rechz2w の ReinitDemod と同じ探りで、0x34 のときだけ行う）。
func (f *HZ2W) reinitDemod() error {
	if f.demodAddr != 0x34 {
		return nil
	}
	for _, kv := range hz2wDemodInit {
		if err := f.demodWrite(kv[0], kv[1]); err != nil {
			return fmt.Errorf("復調器再初期化（0x%02x）: %w", kv[0], err)
		}
	}
	return nil
}

// Tune は freqKHz へ選局する。手順は rechz2w の Tune と同じ:
// チューナー直接 I2C の確認と 10B 書き込み → 電源 on →（0x34 は再初期化）→
// 0x1e/0x1f=0xa8 → 9 ステップ → 0x1e=0x80・0x1f=0x08 → ステップ 8・9 の
// 繰り返し → 電源 off。
func (f *HZ2W) Tune(freqKHz int) error {
	hz := uint32(freqKHz) * 1000
	if hz < 90000000 || hz > 774000000 {
		return fmt.Errorf("周波数が範囲の外（%d Hz）", hz)
	}
	probe, err := f.br.RawI2CWriteRead(rawI2CTargetHZ2W, []byte{hz2wTunerAddr, 0x00}, 4)
	if err != nil {
		return fmt.Errorf("チューナー直接 I2C の確認: %w", err)
	}
	var r [4]byte
	copy(r[:], probe)
	payload := tenbyte.Payload(r)
	fmt.Fprintf(f.log, "チューナー直接 I2C の読み値：% x → 10B 書き込み：% x\n", probe, payload)
	if err := f.br.I2CWrite(rawI2CTargetHZ2W, append([]byte{hz2wTunerAddr, 0x10}, payload[:]...)); err != nil {
		return fmt.Errorf("チューナー直接 I2C の 10B 書き込み: %w", err)
	}
	if err := f.powerChip(0x03); err != nil {
		return fmt.Errorf("電源（0x80）: %w", err)
	}
	if err := f.reinitDemod(); err != nil {
		return err
	}
	if err := f.demodWrite(0x1e, 0xa8); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x1e）: %w", err)
	}
	if err := f.demodWrite(0x1f, 0xa8); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x1f）: %w", err)
	}
	n := FrequencyCode(freqKHz)
	steps := []struct {
		tuner    bool
		reg, val byte
	}{
		{false, 0x25, 0x00},
		{false, 0x23, 0x4d},
		{true, 0x11, 0x00},
		{true, 0x13, 0x15},
		{true, 0x14, byte(n)},
		{true, 0x15, byte(n >> 8)},
		{true, 0x11, 0x02},
		{false, 0x01, 0x40},
		{false, 0x23, 0x4c},
	}
	for _, s := range steps {
		var err error
		if s.tuner {
			err = f.tunerWrite(s.reg, s.val)
		} else {
			err = f.demodWrite(s.reg, s.val)
		}
		if err != nil {
			return fmt.Errorf("選局の書き込み（reg 0x%02x）: %w", s.reg, err)
		}
	}
	if err := f.demodWrite(0x1e, 0x80); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x1e）: %w", err)
	}
	if err := f.demodWrite(0x1f, 0x08); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x1f）: %w", err)
	}
	if err := f.demodWrite(0x01, 0x40); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x01）: %w", err)
	}
	if err := f.demodWrite(0x23, 0x4c); err != nil {
		return fmt.Errorf("選局の書き込み（reg 0x23）: %w", err)
	}
	if err := f.powerChip(0x00); err != nil {
		return fmt.Errorf("電源（0x80）を戻す: %w", err)
	}
	return nil
}

// Locked はロック状態を返す。条件は (0x80 & 0x3f)==0 かつ (0xb0 & 0x0f)>=8
// （recgvmvp の sonylj.LockISDBT と同じ）。
func (f *HZ2W) Locked() (bool, error) {
	v, err := f.demodRead(0x80, 1)
	if err != nil {
		return false, err
	}
	w, err := f.demodRead(0xb0, 1)
	if err != nil {
		return false, err
	}
	return v[0]&0x3f == 0 && w[0]&0x0f >= 8, nil
}

// WaitLock はロックするまで 250ms 間隔でポーリングする。
func (f *HZ2W) WaitLock(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		locked, err := f.Locked()
		if err != nil {
			return err
		}
		if locked {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("ロックしない（%s 待った）", timeout)
		}
		f.sleep(250 * time.Millisecond)
	}
}

// CNR は C/N の目安（dB）を返す。生値は 0x8b〜0x8d の 24 ビット。
// 換算は recgvmvp の sonylj.CNApproxDB と同じ（32.0 − raw/2000、5〜35 で
// クランプ、raw=0 なら 25.0）。
func (f *HZ2W) CNR() (float64, error) {
	v, err := f.demodRead(0x8b, 3)
	if err != nil {
		return 0, err
	}
	raw := uint32(v[0])<<16 | uint32(v[1])<<8 | uint32(v[2])
	return hz2wCNRFromRaw(raw), nil
}

func hz2wCNRFromRaw(raw uint32) float64 {
	if raw == 0 {
		return 25.0
	}
	db := 32.0 - float64(raw)/2000.0
	if db < 5.0 {
		db = 5.0
	}
	if db > 35.0 {
		db = 35.0
	}
	return db
}

// PrepareStream は HZ2W では使わない。ストリームの準備は stream.Starter の
// 解除ラウンドとフィルタ経路（stream.RecordHZ2W）が受け持つ。
func (f *HZ2W) PrepareStream() error {
	return fmt.Errorf("HZ2W のストリーム準備は stream.RecordHZ2W が行う")
}

// Close は何もしない（終了手順は board.Close が受け持つ）。
func (f *HZ2W) Close() error { return nil }

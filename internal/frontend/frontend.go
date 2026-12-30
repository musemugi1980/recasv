// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// MJ110 の表と手順は GV-MACTV の Mac ドライバー（IODataUsbDTV kext）の
// 静的解析と実機確認（GV-MACTV 調査メモ §4）による。
// UT100B の手順は recfriio（waya0125）の internal/ut100b による。

// Package frontend は機種ごとのフロントエンド（復調器＋チューナー）の
// 初期化・選局・ロック判定を、機種プロファイルに応じて切り替える。
package frontend

import (
	"fmt"
	"io"
	"time"

	"recasv/internal/asv5211"
	"recasv/internal/board"
	"recasv/internal/profile"
)

// Frontend は 1 機種分のフロントエンド操作。
type Frontend interface {
	// Init は電源投入と初期化表の送信まで行う。
	Init() error
	// Tune は freqKHz（中心周波数）へ選局する。
	Tune(freqKHz int) error
	// WaitLock はロックするまで timeout まで待つ。
	WaitLock(timeout time.Duration) error
	// Locked は現在のロック状態を返す。
	Locked() (bool, error)
	// CNR は C/N（dB）を返す。
	CNR() (float64, error)
	// PrepareStream は TS を出すための ASIC 側の仕上げ
	// （GV-MACTV: reg 0x05 と 0x10〜0x1f へのガード付き 0 書き込み）。
	// 選局とロックのあと、フィルタ経路の前に呼ぶ。
	PrepareStream() error
	// CardAddr は ASIC の I2C アドレス（Init のあとで確定）。
	CardAddr() uint8
	// Close は基板側の終了手順（機種で要るものだけ）。
	Close() error
}

// env はフロントエンド実装の共通の持ち物。
type env struct {
	br    *asv5211.Bridge
	sleep func(time.Duration)
	log   io.Writer
}

func newEnv(b *board.Board) env {
	sleep := b.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	log := b.Log
	if log == nil {
		log = io.Discard
	}
	return env{br: b.Bridge(), sleep: sleep, log: log}
}

// New は基板のプロファイルに応じたフロントエンドを作る。
func New(b *board.Board) (Frontend, error) {
	e := newEnv(b)
	switch b.Profile.Frontend {
	case profile.FrontendMJ110:
		return &MJ110{env: e, cardAddr: b.Profile.CardAddr}, nil
	case profile.FrontendUT100B:
		return &UT100B{env: e, cardAddr: b.Profile.CardAddr}, nil
	case profile.FrontendHZ2W:
		demod, cardAddr := uint8(0x30), uint8(0x4a)
		if b.Tuner == 1 {
			demod, cardAddr = 0x34, 0x4c
		}
		return &HZ2W{env: e, demodAddr: demod, cardAddr: cardAddr, Tuner: b.Tuner}, nil
	}
	return nil, fmt.Errorf("未知のフロントエンド種別 %d", b.Profile.Frontend)
}

// --- GV-MACTV: Sony SMT-MJ110（復調 I2C 0x30、チューナーは中継 0xfe/0xc0） ---

const demodMJ110 = 0x30

// mj110DemodInit は復調器の初期化表（25 書き込み）。
var mj110DemodInit = [][2]uint8{
	{0x03, 0x80}, {0x09, 0x10}, {0x11, 0x26}, {0x12, 0x0c}, {0x13, 0x2b},
	{0x14, 0x40}, {0x16, 0x00}, {0x1c, 0x2a}, {0x1d, 0xa0}, {0x1e, 0xa8},
	{0x1f, 0xa8}, {0x30, 0x00}, {0x31, 0x0d}, {0x32, 0x79}, {0x34, 0x0f},
	{0x38, 0x00}, {0x39, 0x94}, {0x3a, 0x20}, {0x3b, 0x21}, {0x3c, 0x3f},
	{0x71, 0x00}, {0x75, 0x22}, {0x77, 0x01}, {0x7d, 0x80}, {0xef, 0x01},
}

// mj110TunerInit はチューナーの初期化表（19 書き込み、[fe c0 reg val] の形で送る）。
var mj110TunerInit = [][2]uint8{
	{0x2c, 0x34}, {0x4d, 0x40}, {0x7f, 0x02}, {0x9a, 0x52}, {0x48, 0x5a},
	{0x76, 0x1a}, {0x6a, 0x48}, {0x64, 0x28}, {0x66, 0xe6}, {0x35, 0x0e},
	{0x7e, 0x01}, {0x0b, 0x44}, {0x0c, 0x00}, {0x10, 0x00}, {0x12, 0xca},
	{0x16, 0x90}, {0x32, 0x36}, {0xd8, 0x18}, {0x05, 0x01},
}

// MJ110 は GV-MACTV のフロントエンド。
type MJ110 struct {
	env
	cardAddr uint8
}

// tunerFrame はチューナーへのフレームを、復調器の中継（target 0x30、
// 先頭 [fe c0]）で送る。生ターゲット 0xf0 の経路はこの基板では届かない
// （実機確認済み）ため、必ずこちらを使う。
func (f *MJ110) tunerFrame(bytes ...uint8) error {
	payload := make([]byte, 0, len(bytes)+2)
	payload = append(payload, 0xfe, 0xc0)
	payload = append(payload, bytes...)
	return f.br.I2CWrite(demodMJ110, payload)
}

func (f *MJ110) demodWrite(reg, value uint8) error {
	return f.br.RegWrite(demodMJ110, reg, value)
}

func (f *MJ110) demodRead(reg uint8) (uint8, error) {
	v, _, err := f.br.RegRead(demodMJ110, reg)
	return v, err
}

// Init は FE 電源 GPIO 列と初期化表を送る。
// kext の start() が送る起動 GPIO 3 つは省略できることが実機で確認されている。
func (f *MJ110) Init() error {
	// FE 電源列: (値, mask) = (0x08, 0x7c) → 50ms → (0x00, 0x08) → 70ms →
	// (0x60, 0x60) → 30ms → (0x04, 0x04) → 10ms。
	for _, step := range []struct {
		mask, value uint8
		wait        time.Duration
	}{
		{0x7c, 0x08, 50 * time.Millisecond},
		{0x08, 0x00, 70 * time.Millisecond},
		{0x60, 0x60, 30 * time.Millisecond},
		{0x04, 0x04, 10 * time.Millisecond},
	} {
		if err := f.br.GPIO(step.mask, step.value); err != nil {
			return fmt.Errorf("FE 電源列: %w", err)
		}
		f.sleep(step.wait)
	}
	// 初期化: ff フレーム → 復調表 → ff フレーム → チューナー表 →
	// チューナー 0x10=0x40 → 500ms → 復調表（2 回目）。
	if err := f.tunerFrame(0xff); err != nil {
		return fmt.Errorf("チューナーの ff フレーム: %w", err)
	}
	if err := f.demodInit(); err != nil {
		return err
	}
	if err := f.tunerFrame(0xff); err != nil {
		return fmt.Errorf("チューナーの ff フレーム: %w", err)
	}
	for _, rv := range mj110TunerInit {
		if err := f.tunerFrame(rv[0], rv[1]); err != nil {
			return fmt.Errorf("チューナー初期化（%#02x）: %w", rv[0], err)
		}
	}
	if err := f.tunerFrame(0x10, 0x40); err != nil {
		return fmt.Errorf("チューナー 0x10=0x40: %w", err)
	}
	f.sleep(500 * time.Millisecond)
	if err := f.demodInit(); err != nil {
		return err
	}
	return nil
}

func (f *MJ110) demodInit() error {
	for _, rv := range mj110DemodInit {
		if err := f.demodWrite(rv[0], rv[1]); err != nil {
			return fmt.Errorf("復調初期化（%#02x）: %w", rv[0], err)
		}
	}
	return nil
}

// FrequencyCode は中心周波数（kHz）から PLL の値 V を作る。
// V = (kHz×64 + 500) / 1000。ch27（557143 kHz）で 35657。
func FrequencyCode(freqKHz int) uint16 {
	return uint16((freqKHz*64 + 500) / 1000)
}

// Tune は MJ110 の選局手順（kext の TC_SetFrequency）。
func (f *MJ110) Tune(freqKHz int) error {
	steps := []func() error{
		func() error { return f.demodWrite(0x1c, 0x3a) }, // セレクタ
		func() error { return f.demodWrite(0x1e, 0xa8) }, // TS オフ
		func() error { return f.demodWrite(0x1f, 0xa8) },
		func() error { return f.demodWrite(0x25, 0x00) },
		func() error { return f.demodWrite(0x23, 0x4d) },
		func() error { return f.tunerFrame(0x11, 0x00) },
		func() error { return f.tunerFrame(0x13, 0x15) },
		func() error { // PLL: reg 0x14 = 下位、0x15 = 上位
			v := FrequencyCode(freqKHz)
			return f.tunerFrame(0x14, byte(v), 0x15, byte(v>>8))
		},
		func() error { return f.tunerFrame(0x11, 0x02) },
		func() error { return f.demodWrite(0x01, 0x40) },
		func() error { return f.demodWrite(0x23, 0x4c) },
		func() error { return f.demodWrite(0x1e, 0x80) }, // TS オン
		func() error { return f.demodWrite(0x1f, 0x08) },
		func() error { return f.demodWrite(0x01, 0x40) }, // 8・9 の反復
		func() error { return f.demodWrite(0x23, 0x4c) },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("選局の %d 手目: %w", i+1, err)
		}
	}
	return nil
}

// Locked はロック判定: (0x80 & 0x28)==0 かつ (0xb0 & 0x0f) > 7。
func (f *MJ110) Locked() (bool, error) {
	r80, err := f.demodRead(0x80)
	if err != nil {
		return false, err
	}
	rb0, err := f.demodRead(0xb0)
	if err != nil {
		return false, err
	}
	return r80&0x28 == 0 && rb0&0x0f > 7, nil
}

// WaitLock は 250ms 間隔でロックを確かめる。
func (f *MJ110) WaitLock(timeout time.Duration) error {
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
			return fmt.Errorf("%s 待ってもロックしない", timeout)
		}
		f.sleep(250 * time.Millisecond)
	}
}

// CNR は C/N（dB）。生の値（reg 0x8b〜0x8d、24 ビット）から
// 32.0 − raw/2000 で求める（実機の照合済み）。
func (f *MJ110) CNR() (float64, error) {
	raw, err := f.cnrRaw()
	if err != nil {
		return 0, err
	}
	db := 32.0 - float64(raw)/2000
	if db < 0 {
		db = 0
	}
	if db > 40 {
		db = 40
	}
	return db, nil
}

func (f *MJ110) cnrRaw() (uint32, error) {
	var raw uint32
	for i, reg := range []uint8{0x8b, 0x8c, 0x8d} {
		v, err := f.demodRead(reg)
		if err != nil {
			return 0, err
		}
		raw |= uint32(v) << (16 - 8*i)
	}
	return raw, nil
}

// IFAGC は IF AGC の値（reg 0x82）。アンテナを抜くと 254 付近まで上がる。
func (f *MJ110) IFAGC() (int, error) {
	v, err := f.demodRead(0x82)
	if err != nil {
		return 0, err
	}
	return int(v), nil
}

// PrepareStream は ASIC reg 0x05 = 0x81 と、reg 0x10〜0x1f への
// ガード付き 0 書き込みを行う。これで ASIC の DES 鍵が、
// ホスト側の固定鍵（internal/stream）と一致する状態になる。
func (f *MJ110) PrepareStream() error {
	if err := f.br.RegWrite(f.cardAddr, 0x05, 0x81); err != nil {
		return fmt.Errorf("ASIC reg 0x05: %w", err)
	}
	if err := f.br.GuardedWrite(f.cardAddr, 0x10, make([]byte, 16)); err != nil {
		return fmt.Errorf("ASIC reg 0x10〜0x1f へのガード付き書き込み: %w", err)
	}
	return nil
}

// CardAddr は ASIC のアドレス（0x48 固定）。
func (f *MJ110) CardAddr() uint8 { return f.cardAddr }

// Close は MJ110 では追加の手順は無い（終了は board.Close が受け持つ）。
func (f *MJ110) Close() error { return nil }

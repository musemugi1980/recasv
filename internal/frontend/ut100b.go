// SPDX-License-Identifier: BSD-2-Clause AND MIT
//
// このファイルの初期化・選局の手順と値（レジスタの表、GPIO の順と待ち時間、周波数の式）は、
// recfriio の recfriior5/Hdp.cpp から Go に移したもの。
//   - recfriio: Copyright (c) 2008 FUKAUMI Naoki. 2 条項 BSD（LICENSES/BSD-2-Clause-recfriio.txt）
//   - Hdp.cpp（HDP・UT100B の対応）: tslroom（2012）、stz2012（2016）による recfriio への追加
// レジスタの名前、0x1c を読んでから書く直し、C/N の式、受け始めのデータを捨てる処理は
// waya0125（2026、MIT）。Go への移植は waya0125/recfriio の internal/ut100b
// （MIT）を recasv 用に写したもの。
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
// 1. Redistributions of source code must retain the above copyright
//    notice, this list of conditions and the following disclaimer.
// 2. Redistributions in binary form must reproduce the above copyright
//    notice, this list of conditions and the following disclaimer in the
//    documentation and/or other materials provided with the distribution.
//
// THIS SOFTWARE IS PROVIDED BY THE AUTHOR ``AS IS'' AND ANY EXPRESS OR
// IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES
// OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE DISCLAIMED.
// IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR CONSEQUENTIAL DAMAGES (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

package frontend

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// QRS-UT100B の I2C アドレス
const (
	utDemod    = 0x20 // TC90522 地上波側
	utTuner    = 0xc0 // 復調部の中継の先
	utCardHDUS = 0x5a // ASIE5606（HDUS の基板での場所。まずここを見る）
	utCardHDP  = 0x4a // ASIE5606（UT100B ではこちらで答える）
)

// TC90522 地上波側のレジスタ
const (
	tcAGC1     = 0x01
	tc1C       = 0x1c
	tc1E       = 0x1e
	tc1F       = 0x1f
	tcAGC23    = 0x23
	tcAGC25    = 0x25
	tcCNDAT    = 0x8b // C/N の生の値（0x8b..0x8d の 24 ビット）
	tcRepeater = 0xfe // ここに書くと、続くバイトがチューナーへ中継される
)

// ASIE5606 のレジスタ（TS の設定に使うもの）
const (
	utCardCtrl     = 0x00
	utCard04       = 0x04
	utCardTSMode   = 0x05 // 0x91 = XOR、0x80 = DES
	utCardIdentity = 0x09 // 下位 3 ビットが 6 なら DES の版
	utCardTSKey    = 0x10 // 0x10..0x1f
	utCard80       = 0x80
)

// TS フィルター（チャンネル 0）のレジスタ
const (
	utFilterControl = 0x40
	utFilterXPIDMin = 0x41
	utFilterXPIDMax = 0x43
)

// GPIO
const (
	utGPIOTunerPower = 0x08 // 1 で切る、0 で入れる
	utGPIOCardReset  = 0x11 // ASIE5606 のリセット（1→0→1）
	utGPIOD4         = 0xd4
	utGPIOD5         = 0xd5
)

// チューナーのレジスタ（選局で使うもの）
const (
	utTunerControl = 0x11
	utTuner13      = 0x13
	utTunerFreqLo  = 0x14
	utTunerFreqHi  = 0x15
)

// utDemodInit は復調部の初期値（レジスタと値の組）。
var utDemodInit = [][2]uint8{
	{0x01, 0x00}, {0x02, 0x00}, {0x03, 0x00}, {0x04, 0x00}, {0x05, 0x00}, {0x06, 0x00}, {0x07, 0x00}, {0x08, 0x00},
	{0x0c, 0x00}, {0x11, 0x21}, {0x12, 0x10}, {0x13, 0x03}, {0x14, 0xe0}, {0x15, 0x42}, {0x16, 0x09}, {0x17, 0x20},
	{0x18, 0x29}, {0x19, 0x13}, {0x1a, 0x29}, {0x1b, 0x13}, {0x1c, 0x2a}, {0x1d, 0xaa}, {0x1e, 0xaa}, {0x1f, 0xa8},
	{0x20, 0x00}, {0x21, 0xff}, {0x22, 0x80}, {0x23, 0x4c}, {0x24, 0x4c}, {0x25, 0x80}, {0x26, 0x00}, {0x27, 0x0c},
	{0x28, 0x60}, {0x29, 0x6b}, {0x2a, 0x40}, {0x2b, 0x40}, {0x2c, 0xff}, {0x2d, 0x00}, {0x2e, 0xff}, {0x2f, 0x00},
	{0x30, 0x20}, {0x31, 0x0f}, {0x32, 0x84}, {0x34, 0x0f}, {0x38, 0x00}, {0x39, 0x0f}, {0x3a, 0x20}, {0x3b, 0x21},
	{0x3c, 0x3f}, {0x3d, 0x10}, {0x3e, 0x08}, {0x3f, 0x0c}, {0x40, 0x0c}, {0x41, 0x00}, {0x42, 0x00}, {0x43, 0x4f},
	{0x44, 0xff}, {0x46, 0x20}, {0x47, 0x00}, {0x48, 0x90}, {0x49, 0xe6}, {0x4a, 0x02}, {0x4b, 0x54}, {0x4c, 0x00},
	{0x50, 0x04}, {0x51, 0x58}, {0x52, 0x20}, {0x54, 0x57}, {0x55, 0xf1}, {0x56, 0x20}, {0x57, 0x70}, {0x58, 0x60},
	{0x5c, 0x50}, {0x5d, 0x00}, {0x5e, 0x01}, {0x5f, 0x80}, {0x70, 0x18}, {0x71, 0x00}, {0x72, 0x00}, {0x75, 0x22},
	{0x76, 0x00}, {0x77, 0x01}, {0x7c, 0x00}, {0x7d, 0x52}, {0xba, 0x00}, {0xbb, 0x00}, {0xbc, 0x00}, {0xc2, 0x10},
	{0xc7, 0x00}, {0xe4, 0x1a}, {0xe6, 0x2f}, {0xe9, 0x08}, {0xec, 0x00}, {0xef, 0x00},
}

// utTunerInit はチューナー（0xc0）の初期化。型番が分からないので、レジスタは番号のまま。
var utTunerInit = [][2]uint8{
	{0x2c, 0x44}, {0x4d, 0x40}, {0x7f, 0x02}, {0x9a, 0x52}, {0x48, 0x5a}, {0x76, 0x1a},
	{0x6a, 0x48}, {0x64, 0x28}, {0x66, 0xe6}, {0x35, 0x11}, {0x7e, 0x01}, {0x0b, 0x99},
	{0x0c, 0x00}, {0x10, 0x40}, {0x12, 0xca}, {0x16, 0x90}, {0x32, 0x36}, {0xd8, 0x18},
	{0x05, 0x01},
}

// UT100B は QRS-UT100B のフロントエンド（recfriio の UsbProcBegin 相当）。
type UT100B struct {
	env
	cardAddr uint8
	open     bool
}

// errs は続けて送る命令の最初の失敗を覚えておく。
type utErrs struct{ err error }

func (e *utErrs) do(err error) {
	if e.err == nil && err != nil {
		e.err = err
	}
}

func (t *UT100B) regWrite(e *utErrs, addr, reg, value uint8) {
	if e.err != nil {
		return
	}
	// recfriio と同じく、状態が 1 でなくても失敗にはしない。
	_, err := t.br.RegWriteStatus(addr, reg, value)
	e.do(err)
}

func (t *UT100B) regRead(e *utErrs, addr, reg uint8) uint8 {
	if e.err != nil {
		return 0
	}
	// この基板の復調器は読み出しに状態 0 を返す（値は返る）。
	// recfriio は状態を見ずに値を使うので、それに合わせる。
	v, _, err := t.br.RegReadStatus(addr, reg)
	e.do(err)
	return v
}

func (t *UT100B) gpio(e *utErrs, mask, value uint8) {
	if e.err == nil {
		e.do(t.br.GPIO(mask, value))
	}
}

// tunerSend は復調部の中継（0xfe）を通して、チューナー（0xc0）へバイト列を送る。
func (t *UT100B) tunerSend(e *utErrs, bytes ...uint8) {
	if e.err == nil {
		e.do(t.br.I2CWrite(utDemod, append([]uint8{tcRepeater, utTuner}, bytes...)))
	}
}

func (t *UT100B) wait(ms int) { t.sleep(time.Duration(ms) * time.Millisecond) }

// Init はチューナーの電源を入れ、復調部・チューナー・ASIE5606 を初期化する
// （recfriio の UsbProcBegin）。
func (t *UT100B) Init() error {
	var e utErrs
	tsMode := uint8(0x91)
	t.cardAddr = utCardHDUS

	if _, err := t.br.CustomerInfo(); err != nil {
		e.do(err)
	}
	if e.err == nil {
		_, err := t.br.SysCtrlRead(0x0002)
		e.do(err)
	}
	t.gpio(&e, 0xfb, 0x07)
	if e.err == nil {
		e.do(t.br.GPIOEx(0x02, 0x00))
	}

	// 電源を切る
	t.gpio(&e, utGPIOD4, 0x00)
	t.gpio(&e, utGPIOTunerPower, utGPIOTunerPower)
	t.wait(50)
	if e.err == nil {
		_, err := t.br.SysCtrlRead(0x0002)
		e.do(err)
	}

	// チューナーの電源を入れる
	t.gpio(&e, utGPIOTunerPower, utGPIOTunerPower)
	t.wait(50)
	t.gpio(&e, utGPIOTunerPower, 0x00)
	t.wait(150)
	t.gpio(&e, utGPIOCardReset, 0xff)
	t.wait(50)
	t.gpio(&e, utGPIOD5, 0x00)
	t.wait(50)
	t.gpio(&e, utGPIOD5, 0xff)
	t.wait(100)

	// チューナーと復調部の初期化
	t.tunerSend(&e, 0xff) // 1 バイトだけ 0xff を送る（リセットと見られる）
	for _, rv := range utDemodInit {
		t.regWrite(&e, utDemod, rv[0], rv[1])
	}
	t.regWrite(&e, utDemod, tc1C, t.regRead(&e, utDemod, tc1C)&0xeb|0x28)
	for _, rv := range utTunerInit {
		t.tunerSend(&e, rv[0], rv[1])
	}

	// ASIE5606 の電源・リセット
	t.gpio(&e, utGPIOCardReset, 0xff)
	t.wait(50)
	t.gpio(&e, utGPIOCardReset, 0x00)
	t.wait(50)
	t.gpio(&e, utGPIOCardReset, 0xff)
	t.wait(100)

	// ASIE5606 がどちらのアドレスで答えるか、どの版かを見る。
	// recfriio と同じく、状態（ok）でアドレスを判別する。
	if e.err == nil {
		identity, ok, err := t.br.RegReadStatus(t.cardAddr, utCardIdentity)
		e.do(err)
		if e.err == nil && !ok {
			t.cardAddr = utCardHDP
			identity, _, err = t.br.RegReadStatus(t.cardAddr, utCardIdentity)
			e.do(err)
		}
		if identity&7 == 6 {
			tsMode = 0x80 // DES
		}
	}
	if e.err == nil {
		// recfriio は答えの状態も中身も見ない（送るだけ）。
		_, err := t.br.RawSend(0x0a, 0, 0, 1)
		e.do(err)
	}
	t.wait(30)

	// USB 転送の TS にかける暗号の方式と、0x10..0x1f への 0 の書き込み。
	// この普通の書き込みでは鍵は変わらないが、無いと TS が出てこない。
	t.regWrite(&e, t.cardAddr, utCardTSMode, tsMode)
	for reg := uint8(utCardTSKey); reg < utCardTSKey+0x10; reg++ {
		t.regWrite(&e, t.cardAddr, reg, 0x00)
	}
	if e.err != nil {
		return e.err
	}
	if tsMode != 0x80 {
		return errors.New("ASIE5606 が DES の版ではない（この版の USB 転送の暗号は扱えない）")
	}
	t.open = true
	return nil
}

// Tune は周波数 freqKHz を選び、TS を流し始める（recfriio の setChannel）。
// フィルタ設定と要求 0x06（開始）まで含む。
func (t *UT100B) Tune(freqKHz int) error {
	if !t.open {
		return errors.New("チューナーを開いていない")
	}
	var e utErrs
	code := FrequencyCode(freqKHz)          // 1/64 MHz 単位
	const xpidMin, xpidMax = 0x1fff, 0x1fff // ヌルパケットだけ捨てる

	// 選局の前の復調部の設定
	t.regWrite(&e, utDemod, tc1C, t.regRead(&e, utDemod, tc1C)&0xfb|0x38)
	t.regWrite(&e, utDemod, tcAGC25, 0x00)
	t.regWrite(&e, utDemod, tcAGC23, 0x4d)
	t.regWrite(&e, utDemod, tc1E, 0xaa)
	t.regWrite(&e, utDemod, tc1F, 0xa8)

	// チューナーに周波数を書く
	t.tunerSend(&e, utTunerControl, 0x00)
	t.tunerSend(&e, utTuner13, 0x15)
	t.tunerSend(&e, utTunerFreqLo, uint8(code))
	t.tunerSend(&e, utTunerFreqHi, uint8(code>>8))
	t.tunerSend(&e, utTunerControl, 0x02)

	// 選局の後の復調部の設定
	t.regWrite(&e, utDemod, tc1E, 0xa2)
	t.regWrite(&e, utDemod, tc1F, 0x08)
	t.regWrite(&e, utDemod, tcAGC1, 0x40)
	t.regWrite(&e, utDemod, tcAGC23, 0x4c)

	// TS フィルター（チャンネル 0）: リセットし、入力・動作を有効にして、捨てる PID を決める
	if e.err == nil {
		e.do(t.br.FilterReset(0, 1))
	}
	if e.err == nil {
		v, err := t.br.FilterRead(utFilterControl)
		e.do(err)
		if e.err == nil {
			e.do(t.br.FilterWrite8(utFilterControl, v|0x0f))
		}
	}
	if e.err == nil {
		e.do(t.br.FilterWrite16(utFilterXPIDMin, xpidMin))
	}
	if e.err == nil {
		e.do(t.br.FilterWrite16(utFilterXPIDMax, xpidMax))
	}

	// 受信を始める（チャンネル 0）
	if e.err == nil {
		e.do(t.br.StreamStart(0))
	}
	t.wait(150)
	return e.err
}

// CNR は復調部の C/N（dB）と生の値を返す。式は Linux の tc90522 ドライバーの地上波のもの。
func (t *UT100B) CNR() (float64, error) {
	raw, err := t.cnrRaw()
	if err != nil {
		return 0, err
	}
	return utCNRFromRaw(raw), nil
}

func (t *UT100B) cnrRaw() (uint32, error) {
	var e utErrs
	raw := uint32(t.regRead(&e, utDemod, tcCNDAT)) << 16
	raw |= uint32(t.regRead(&e, utDemod, tcCNDAT+1)) << 8
	raw |= uint32(t.regRead(&e, utDemod, tcCNDAT+2))
	return raw, e.err
}

// utCNRFromRaw は C/N の生の値を dB にする。
func utCNRFromRaw(raw uint32) float64 {
	if raw == 0 {
		return 0
	}
	p := 10 * math.Log10(5505024/float64(raw))
	cnr := 0.000024*p*p*p*p - 0.0016*p*p*p + 0.0398*p*p + 0.5491*p + 3.0965
	if cnr < 0 {
		cnr = 0
	}
	return cnr
}

// Locked は C/N の生の値が取れることで代用する（recfriio の手順に
// ロックレジスタの読みは無い）。
func (t *UT100B) Locked() (bool, error) {
	raw, err := t.cnrRaw()
	if err != nil {
		return false, err
	}
	return raw != 0, nil
}

// WaitLock は C/N の生の値が取れるまで待つ。
func (t *UT100B) WaitLock(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		locked, err := t.Locked()
		if err != nil {
			return err
		}
		if locked {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s 待っても C/N が取れない", timeout)
		}
		t.sleep(250 * time.Millisecond)
	}
}

// PrepareStream は UT100B では Init/Tune で済んでいるため何もしない。
func (t *UT100B) PrepareStream() error { return nil }

// CardAddr は Init で確定した ASIE5606 のアドレス。
func (t *UT100B) CardAddr() uint8 { return t.cardAddr }

// Close は受信を止め、電源を切る（recfriio の UsbProcEnd）。
func (t *UT100B) Close() error {
	if !t.open {
		return nil
	}
	t.open = false
	var e utErrs
	t.wait(100)
	e.do(t.br.StreamStop(0))
	if e.err == nil {
		e.do(t.br.FilterReset(0, 1))
	}
	t.regWrite(&e, t.cardAddr, utCard80, 0x00)
	t.regWrite(&e, t.cardAddr, utCard04, 0x00)
	t.regWrite(&e, t.cardAddr, utCardCtrl, 0x00)

	// 電源を切る
	t.wait(50)
	t.gpio(&e, utGPIOD4, 0x00)
	t.gpio(&e, utGPIOTunerPower, utGPIOTunerPower)
	t.wait(50)
	return e.err
}

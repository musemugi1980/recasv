// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// rechz2w の internal/frontend の試験を、recasv の HZ2W の形
// （Tune は kHz、Init は 0x34 のときに 0x30 も先に初期化する）に
// 合わせて写したもの。

package frontend

import (
	"bytes"
	"io"
	"testing"
	"time"

	"recasv/internal/asv5211"

	"github.com/musemugi1980/reccommon/usbdev"
)

func newTestHZ2W(mock *usbdev.Mock, demod uint8) *HZ2W {
	cardAddr := uint8(0x4a)
	tuner := 0
	if demod == 0x34 {
		cardAddr = 0x4c
		tuner = 1
	}
	return &HZ2W{
		env:       env{br: asv5211.New(mock), sleep: func(time.Duration) {}, log: io.Discard},
		demodAddr: demod, cardAddr: cardAddr, Tuner: tuner,
	}
}

// i2cWrites は、記録された 0x0d/0x0e の呼び出しから I2CWrite ごとの
// バイト列を取り出す。
func i2cWrites(t *testing.T, calls []usbdev.ControlCall) [][]byte {
	t.Helper()
	var writes [][]byte
	var cur []byte
	for _, c := range calls {
		switch c.Request {
		case asv5211.ReqI2CFill:
			n := len(c.Data) - 1
			p0 := byte(c.Value >> 8)
			p1 := byte(c.Index)
			p2 := byte(c.Index >> 8)
			switch n {
			case 3:
				cur = append(cur, p0, p1, p2)
			case 2:
				cur = append(cur, p0, p1)
			case 1:
				cur = append(cur, p0)
			default:
				t.Fatalf("0x0d の dataLength が %d", n)
			}
		case asv5211.ReqI2CSend:
			writes = append(writes, append([]byte(nil), cur...))
			cur = nil
		}
	}
	if len(cur) != 0 {
		t.Fatalf("0x0e で終わっていない I2C 書き込みがある: %x", cur)
	}
	return writes
}

func TestHZ2WTuneSteps(t *testing.T) {
	mock := &usbdev.Mock{}
	f := newTestHZ2W(mock, 0x30)
	if err := f.Tune(557143); err != nil {
		t.Fatalf("Tune: %v", err)
	}
	writes := i2cWrites(t, mock.Calls)
	// モックのプローブ読みは 0 が 4 バイトなので、10B 書き込みの値は
	// tenbyte.Payload([4]byte{}) = 5a c6 b3 17 e2 0d f8 49。
	n := FrequencyCode(557143)
	want := [][]byte{
		{0xc0, 0x00},
		{0xc0, 0x10, 0x5a, 0xc6, 0xb3, 0x17, 0xe2, 0x0d, 0xf8, 0x49},
		{0x80, 0x05, 0x03, 0x00},
		{0x30, 0x1e, 0xa8},
		{0x30, 0x1f, 0xa8},
		{0x30, 0x25, 0x00},
		{0x30, 0x23, 0x4d},
		{0x30, 0xfe, 0xc0, 0x11, 0x00},
		{0x30, 0xfe, 0xc0, 0x13, 0x15},
		{0x30, 0xfe, 0xc0, 0x14, byte(n)},
		{0x30, 0xfe, 0xc0, 0x15, byte(n >> 8)},
		{0x30, 0xfe, 0xc0, 0x11, 0x02},
		{0x30, 0x01, 0x40},
		{0x30, 0x23, 0x4c},
		{0x30, 0x1e, 0x80},
		{0x30, 0x1f, 0x08},
		{0x30, 0x01, 0x40},
		{0x30, 0x23, 0x4c},
		{0x80, 0x05, 0x00, 0x00},
	}
	if len(writes) != len(want) {
		t.Fatalf("I2C 書き込みは %d 回のはずが %d 回: %x", len(want), len(writes), writes)
	}
	for i, w := range want {
		if !bytes.Equal(writes[i], w) {
			t.Fatalf("書き込み %d は % x のはずが % x", i, w, writes[i])
		}
	}
}

// mockDemodRead は、復調器のレジスタ読み出しに決まった値を返す Mock。
func mockDemodRead(values map[byte][]byte) *usbdev.Mock {
	var lastReg byte
	return &usbdev.Mock{Handler: func(c usbdev.ControlCall) ([]byte, error) {
		if c.Request == asv5211.ReqI2CFill && len(c.Data)-1 == 2 {
			if byte(c.Value>>8) == 0x30 {
				lastReg = byte(c.Index)
			}
		}
		out := make([]byte, len(c.Data))
		if len(out) > 0 {
			out[0] = 1
		}
		if c.Request == asv5211.ReqRawI2CRead {
			if v, ok := values[lastReg]; ok {
				copy(out[1:], v)
			}
		}
		return out, nil
	}}
}

func TestHZ2WLocked(t *testing.T) {
	cases := []struct {
		r80, rb0 uint8
		want     bool
	}{
		{0x00, 0xa9, true},  // 実機のロック時
		{0x47, 0xa9, false}, // 0x80 の下位 6 ビットが立つ
		{0x00, 0x07, false}, // 0xb0 の下位 4 ビットが 8 未満
	}
	for _, tc := range cases {
		mock := mockDemodRead(map[byte][]byte{0x80: {tc.r80}, 0xb0: {tc.rb0}})
		f := newTestHZ2W(mock, 0x30)
		got, err := f.Locked()
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("0x80=%#02x 0xb0=%#02x で locked=%v；%v が欲しい", tc.r80, tc.rb0, got, tc.want)
		}
	}
}

func TestHZ2WCNR(t *testing.T) {
	mock := mockDemodRead(map[byte][]byte{0x8b: {0x00, 0x0a, 0x00}})
	f := newTestHZ2W(mock, 0x30)
	db, err := f.CNR()
	if err != nil {
		t.Fatal(err)
	}
	if db < 30.71 || db > 30.73 {
		t.Fatalf("C/N は 30.72 dB のはずが %v", db)
	}
	if got := hz2wCNRFromRaw(0); got != 25.0 {
		t.Fatalf("raw=0 は 25.0 dB のはずが %v", got)
	}
	if got := hz2wCNRFromRaw(0xffffff); got != 5.0 {
		t.Fatalf("大きい raw は 5.0 dB のはずが %v", got)
	}
}

// TestHZ2WInitFinal1C は、Init の最後の 0x1c が系統で違うことを確かめる。
// 0x34 の Init は、先に 0x30 の初期化（51 回）も行うため合計 129 回になる
// （0x30 分の最後の電源 off を含む）。
func TestHZ2WInitFinal1C(t *testing.T) {
	for _, tc := range []struct {
		demod uint8
		want  byte
		total int
		last  int // 自系統の最後の 0x1c 書き込みの番号
	}{
		{0x30, 0x2a, 51, 48},
		{0x34, 0x3a, 51 + 77, 51 + 48},
	} {
		mock := &usbdev.Mock{}
		f := newTestHZ2W(mock, tc.demod)
		if err := f.Init(); err != nil {
			t.Fatalf("Init(0x%02x): %v", tc.demod, err)
		}
		writes := i2cWrites(t, mock.Calls)
		if len(writes) != tc.total {
			t.Fatalf("Init(0x%02x) の I2C 書き込みは %d 回のはずが %d 回", tc.demod, tc.total, len(writes))
		}
		if !bytes.Equal(writes[tc.last], []byte{tc.demod, 0x1c, tc.want}) {
			t.Fatalf("Init(0x%02x) の最後の 0x1c は % x のはずが % x", tc.demod, []byte{tc.demod, 0x1c, tc.want}, writes[tc.last])
		}
	}
}

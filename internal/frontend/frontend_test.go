// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

package frontend

import (
	"bytes"
	"testing"
	"time"

	"recasv/internal/asv5211"

	"github.com/musemugi1980/reccommon/usbdev"
)

func newTestMJ110(mock *usbdev.Mock) *MJ110 {
	return &MJ110{
		env:      env{br: asv5211.New(mock), sleep: func(time.Duration) {}},
		cardAddr: 0x48,
	}
}

func TestFrequencyCode(t *testing.T) {
	if v := FrequencyCode(557143); v != 35657 {
		t.Errorf("ch27 の V = %d；35657 が欲しい", v)
	}
}

// TestMJ110InitPowerSequence は FE 電源列の GPIO が順どおりに出るか確かめる。
func TestMJ110InitPowerSequence(t *testing.T) {
	mock := &usbdev.Mock{}
	f := newTestMJ110(mock)
	if err := f.Init(); err != nil {
		t.Fatal(err)
	}
	var gpio []uint16
	for _, c := range mock.Calls {
		if c.Request == asv5211.ReqGPIO {
			gpio = append(gpio, c.Value)
		}
	}
	// (値 | mask<<8): (0x08, 0x7c) → (0x00, 0x08) → (0x60, 0x60) → (0x04, 0x04)
	want := []uint16{0x7c08, 0x0800, 0x6060, 0x0404}
	if len(gpio) < len(want) {
		t.Fatalf("GPIO の呼び出しが %d 回；%d 回以上が欲しい", len(gpio), len(want))
	}
	for i, w := range want {
		if gpio[i] != w {
			t.Errorf("GPIO %d 回目 = %#04x；%#04x が欲しい", i, gpio[i], w)
		}
	}
}

// fillGroups は I2C の溜め送りの呼び出しを、送信（0x0e）ごとのバイト列に組み立てる。
func fillGroups(calls []usbdev.ControlCall) [][]byte {
	var groups [][]byte
	var cur []byte
	flush := func() {
		if cur != nil {
			groups = append(groups, cur)
			cur = nil
		}
	}
	for _, c := range calls {
		switch c.Request {
		case asv5211.ReqI2CFill:
			offset := int(c.Value & 0xff)
			for len(cur) < offset {
				cur = append(cur, 0)
			}
			b0 := byte(c.Value >> 8)
			b1 := byte(c.Index)
			b2 := byte(c.Index >> 8)
			chunk := []byte{b0, b1, b2}
			// 末尾の短いチャンクは Index の形で判別する（2 バイトは Index 上位が 0、
			// 1 バイトは Index が 0）。ここでは PLL フレーム（3 バイト×2）だけを見る。
			cur = append(cur[:offset], chunk...)
		case asv5211.ReqI2CSend:
			flush()
		}
	}
	flush()
	return groups
}

// TestMJ110TunePLL は ch27 の選局で PLL フレーム [fe c0 14 49 15 8b] が
// バッファ方式で送られるか確かめる（0x49 が下位、0x8b が上位）。
func TestMJ110TunePLL(t *testing.T) {
	mock := &usbdev.Mock{}
	f := newTestMJ110(mock)
	if err := f.Tune(557143); err != nil {
		t.Fatal(err)
	}
	want := []byte{0xfe, 0xc0, 0x14, 0x49, 0x15, 0x8b}
	for _, g := range fillGroups(mock.Calls) {
		if bytes.Contains(g, want) {
			return
		}
	}
	t.Errorf("PLL フレーム % x が送られていない", want)
}

// TestMJ110Locked はロック判定（(0x80&0x28)==0 かつ (0xb0&0x0f)>7）を確かめる。
func TestMJ110Locked(t *testing.T) {
	cases := []struct {
		r80, rb0 uint8
		want     bool
	}{
		{0x00, 0xa9, true},  // 実機のロック時
		{0x00, 0xa7, false}, // 下位 4 ビットが 7 はロックではない
		{0xaf, 0xa0, false}, // アンテナを抜いた状態
		{0x28, 0xa9, false}, // 0x80 のビットが立っている
	}
	for _, tc := range cases {
		mock := &usbdev.Mock{}
		mock.Handler = func(c usbdev.ControlCall) ([]byte, error) {
			if c.Request == asv5211.ReqRegRead {
				reg := byte(c.Value >> 8)
				switch reg {
				case 0x80:
					return []byte{1, tc.r80}, nil
				case 0xb0:
					return []byte{1, tc.rb0}, nil
				}
			}
			return []byte{1, 0}, nil
		}
		f := newTestMJ110(mock)
		got, err := f.Locked()
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("0x80=%#02x 0xb0=%#02x で locked=%v；%v が欲しい", tc.r80, tc.rb0, got, tc.want)
		}
	}
}

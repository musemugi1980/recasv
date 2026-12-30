// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

// Package profile は ASV5211 系の機種ごとの差分（warm の USB ID、ASIC の
// I2C アドレス、フロントエンドの種類）を 1 か所に集める。
// cold の USB ID は全機種共通（1738:5211）で判別できないため、
// 機種は warm の ID で決まる。
package profile

import (
	"github.com/musemugi1980/reccommon/usbfs"
)

// Frontend はフロントエンドの実装の種類。
type Frontend int

const (
	// FrontendMJ110 は GV-MACTV（Sony SMT-MJ110、復調は I2C 0x30）。
	FrontendMJ110 Frontend = iota
	// FrontendUT100B は QRS-UT100B（復調は I2C 0x20、TC90522 系）。
	FrontendUT100B
	// FrontendHZ2W は GV-MVP/HZ2W（2 系統、復調は生 I2C 0xf0 経由で
	// 0x30／0x34、ASIC は 0x4a／0x4c、カードは 5606B 方式）。
	FrontendHZ2W
)

// Profile は 1 機種分の差分。
type Profile struct {
	Name string
	// WarmID はファームウェア送信後の USB ID。
	WarmID usbfs.ID
	// CardAddr は ASIC（ASIE5606 系）の I2C アドレス。
	// UT100B では基板により 0x5a のこともある（frontend の Init が確定させる）。
	CardAddr uint8
	Frontend Frontend
	// BulkEP は TS のバルク IN エンドポイント。
	BulkEP uint8
	// StreamStartInTune は、選局の中でストリーム開始まで済ませる機種か。
	// UT100B（recfriio の手順）は Tune の中でフィルタ設定と要求 0x06 まで送る。
	// GV-MACTV は URB を張ってからフィルタ経路と要求 0x06 を送る。
	StreamStartInTune bool
	// WatchdogRaw は、周期処理の要求 0x22 を wLength=1（状態バイトだけ）で
	// 送る機種か。GV-MACTV の純正ファームは wLength=2 で毎回 STALL し、
	// HZ2W でも wLength=2 で録画のたびに STALL が出たため、両機種とも
	// wLength=1 で送る（2026-12-30 の実機確認）。
	WatchdogRaw bool
}

// MACTV は I-O DATA GV-MACTV（初代 m2TV）。
var MACTV = &Profile{
	Name:        "GV-MACTV",
	WarmID:      usbfs.ID{Vendor: 0x04bb, Product: 0x0523},
	CardAddr:    0x48,
	Frontend:    FrontendMJ110,
	BulkEP:      0x81,
	WatchdogRaw: true,
}

// HZ2W は I-O DATA GV-MVP/HZ2W。2 系統あり、CardAddr と BulkEP は
// 1 系統目（チューナー 0）のもの。2 系統目は ASIC 0x4c、バルク 0x82。
// チューナーの選択は Board.Tuner で持ち、frontend が解釈する。
var HZ2W = &Profile{
	Name:        "GV-MVP/HZ2W",
	WarmID:      usbfs.ID{Vendor: 0x04bb, Product: 0x0526},
	CardAddr:    0x4a,
	Frontend:    FrontendHZ2W,
	BulkEP:      0x81,
	WatchdogRaw: true,
}

// UT100B は Quixun QRS-UT100B。
var UT100B = &Profile{
	Name:              "QRS-UT100B",
	WarmID:            usbfs.ID{Vendor: 0x3275, Product: 0x7020},
	CardAddr:          0x4a,
	Frontend:          FrontendUT100B,
	BulkEP:            0x81,
	StreamStartInTune: true,
}

// All は対応機種の一覧。
func All() []*Profile { return []*Profile{MACTV, UT100B, HZ2W} }

// ByWarmID は warm の USB ID から機種を引く。
func ByWarmID(id usbfs.ID) (*Profile, bool) {
	for _, p := range All() {
		if p.WarmID == id {
			return p, true
		}
	}
	return nil, false
}

// ByName は名前（"mactv" / "ut100b"）から機種を引く。
func ByName(name string) (*Profile, bool) {
	switch name {
	case "mactv", "GV-MACTV":
		return MACTV, true
	case "ut100b", "QRS-UT100B":
		return UT100B, true
	case "hz2w", "GV-MVP/HZ2W":
		return HZ2W, true
	}
	return nil, false
}

// ColdID は全機種共通の cold の USB ID。
var ColdID = usbfs.ID{Vendor: 0x1738, Product: 0x5211}

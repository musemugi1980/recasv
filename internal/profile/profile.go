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
}

// MACTV は I-O DATA GV-MACTV（初代 m2TV）。
var MACTV = &Profile{
	Name:     "GV-MACTV",
	WarmID:   usbfs.ID{Vendor: 0x04bb, Product: 0x0523},
	CardAddr: 0x48,
	Frontend: FrontendMJ110,
	BulkEP:   0x81,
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
func All() []*Profile { return []*Profile{MACTV, UT100B} }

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
	}
	return nil, false
}

// ColdID は全機種共通の cold の USB ID。
var ColdID = usbfs.ID{Vendor: 0x1738, Product: 0x5211}

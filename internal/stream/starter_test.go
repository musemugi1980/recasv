// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

package stream

import (
	"bytes"
	"testing"
)

// TestSeedBCipherMatchesDefault は、シード b の鍵の組が、0x10〜0x1f を
// 全部 0 にしたときの固定鍵（NewStreamCipher）と一致することを確かめる。
// 両者は別々の出所（rechz2w のシード表と recfriio の固定鍵）から来ている。
func TestSeedBCipherMatchesDefault(t *testing.T) {
	sd, err := LookupSeed("b")
	if err != nil {
		t.Fatal(err)
	}
	if !sd.HasDES() {
		t.Fatal("シード b に DES 鍵が無い")
	}
	in := make([]byte, PacketSize)
	for i := range in {
		in[i] = byte(i*7 + 3)
	}
	in[0] = 0x47
	a := make([]byte, PacketSize)
	NewStreamCipher().DecryptPacket(a, in)
	b := make([]byte, PacketSize)
	NewStreamCipherWithKeys(sd.Whitening, sd.KeyHead, sd.KeyTail).DecryptPacket(b, in)
	if !bytes.Equal(a, b) {
		t.Fatal("シード b の鍵と固定鍵で復号結果が違う")
	}
}

func TestLookupSeed(t *testing.T) {
	for _, name := range []string{"a", "b", "c"} {
		sd, err := LookupSeed(name)
		if err != nil {
			t.Fatalf("LookupSeed(%q): %v", name, err)
		}
		if sd.Name != name {
			t.Fatalf("LookupSeed(%q) の名前が %q", name, sd.Name)
		}
	}
	if _, err := LookupSeed("calc"); err == nil {
		t.Fatal("calc が通ってしまった（record では未対応）")
	}
	// 観測シード c は DES 鍵が未確定。
	sd, _ := LookupSeed("c")
	if sd.HasDES() {
		t.Fatal("シード c に DES 鍵があることになっている")
	}
}

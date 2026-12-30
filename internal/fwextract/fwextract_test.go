// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

package fwextract

import (
	"bytes"
	"crypto/aes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// TestExtractMacLoaderMACTV は、手元の GV-MACTV のローダー（あれば）から
// 取り出して、既知のハッシュと起動アドレスに一致するか確かめる。
func TestExtractMacLoaderMACTV(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "workspace", "gv-mactv", "pkg",
		"IODataLoader.kext", "Contents", "MacOS", "AsicenUsbLoader")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("手元のローダーが無い: %v", err)
	}
	result, err := ExtractMacLoader(data)
	if err != nil {
		t.Fatal(err)
	}
	const wantDigest = "201cc0787d2dfc6e8d96a9c2eaa69d8209ad0fc5e124b701c9454a3adfcffac4"
	if result.Digest != wantDigest {
		t.Errorf("SHA-256 = %s；%s が欲しい", result.Digest, wantDigest)
	}
	if result.Index != 0x538d {
		t.Errorf("起動アドレス = %#04x；0x538d が欲しい", result.Index)
	}
}

// encodeWindows は Windows 形式の格納を作る（試験用）。
func encodeWindows(plain []byte) []byte {
	out := make([]byte, len(plain))
	for i, b := range plain {
		out[i] = b + 1
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		panic(err)
	}
	for offset := 0; offset+16 <= len(out); offset += 16 {
		block.Encrypt(out[offset:offset+16], out[offset:offset+16])
	}
	return out
}

// encodeMacOrder は系統 A の格納を作る（試験用）。Quixun の Windows
// ローダーはこの系統だった。
func encodeMacOrder(plain []byte) []byte {
	out := make([]byte, len(plain))
	copy(out, plain)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		panic(err)
	}
	for offset := 0; offset+16 <= len(out); offset += 16 {
		block.Encrypt(out[offset:offset+16], out[offset:offset+16])
	}
	for i := range out {
		out[i]++
	}
	return out
}

func plainImage(fill byte) []byte {
	plain := make([]byte, imageSize)
	for i := range plain {
		plain[i] = fill + byte(i*7)
	}
	for _, hole := range holes {
		for offset := hole.start; offset < hole.end; offset++ {
			plain[offset] = 0
		}
	}
	return plain
}

func sysFile(images ...struct {
	index  uint16
	stored []byte
}) []byte {
	var file bytes.Buffer
	file.Write(bytes.Repeat([]byte{0x5a}, 0x123))
	for _, im := range images {
		var indexBytes [8]byte
		binary.LittleEndian.PutUint16(indexBytes[:2], im.index)
		file.Write(indexBytes[:])
		file.Write(im.stored)
		file.Write(bytes.Repeat([]byte{0xa5}, 0x40))
	}
	return file.Bytes()
}

// TestExtractWindowsLoaderMacOrder は、系統 A で格納されたイメージが
// .sys から取り出せるか確かめる（Quixun のローダーの実測）。
func TestExtractWindowsLoaderMacOrder(t *testing.T) {
	plain := plainImage(3)
	file := sysFile(struct {
		index  uint16
		stored []byte
	}{0x5399, encodeMacOrder(plain)})
	result, err := ExtractWindowsLoader(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Image, plain) {
		t.Error("取り出したイメージが元のイメージと違う")
	}
	if result.Index != 0x5399 {
		t.Errorf("起動アドレス = %#04x；0x5399 が欲しい", result.Index)
	}
}

// TestExtractWindowsLoaderTwoImages は、系統の違う 2 つの版が入った
// ファイルで、先頭の版（古い版の実物ではないもの）が返ることを確かめる。
// 古い版を飛ばす選別は、実物の Quixun ローダーでの抽出で確かめる
// （合成では d134890d… の原像が作れないため）。
func TestExtractWindowsLoaderTwoImages(t *testing.T) {
	first := plainImage(11)
	second := plainImage(29)
	file := sysFile(
		struct {
			index  uint16
			stored []byte
		}{0x515f, encodeWindows(first)},
		struct {
			index  uint16
			stored []byte
		}{0x5399, encodeMacOrder(second)},
	)
	result, err := ExtractWindowsLoader(file)
	if err != nil {
		t.Fatal(err)
	}
	// 1 つ目は未知のハッシュ（古い版の実物ではない）なので、先頭が返る。
	if !bytes.Equal(result.Image, first) {
		t.Error("先頭のイメージが返らなかった")
	}
}

// TestExtractWindowsLoaderSynthetic は、既知のイメージを Windows 形式で
// 格納した合成ファイルから取り出せるか確かめる。
func TestExtractWindowsLoaderSynthetic(t *testing.T) {
	plain := make([]byte, imageSize)
	for i := range plain {
		plain[i] = byte(i * 7)
	}
	for _, hole := range holes {
		for offset := hole.start; offset < hole.end; offset++ {
			plain[offset] = 0
		}
	}
	stored := encodeWindows(plain)

	// ダミーのファイル: 先頭に適当なバイト列、起動アドレス（イメージの 8 バイト前）、格納イメージ。
	var file bytes.Buffer
	file.Write(bytes.Repeat([]byte{0x5a}, 0x123))
	var indexBytes [8]byte
	binary.LittleEndian.PutUint16(indexBytes[:2], 0x5583)
	file.Write(indexBytes[:])
	file.Write(stored)
	file.Write(bytes.Repeat([]byte{0xa5}, 0x40))

	result, err := ExtractWindowsLoader(file.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Image, plain) {
		t.Error("取り出したイメージが元のイメージと違う")
	}
	if result.Index != 0x5583 {
		t.Errorf("起動アドレス = %#04x；0x5583 が欲しい", result.Index)
	}
}

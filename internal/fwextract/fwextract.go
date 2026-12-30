// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// 抽出の形式（格納の変換、穴の位置、起動アドレスの置き場所）は、
// GV-MACTV の Mac ドライバーの実機調査（GV-MACTV 調査メモ）と、
// asicen-userland／px4_drv fwtool の公開資料による。

// Package fwextract は、手元の公式ドライバから ASV5211 のファームウェアを
// 取り出す。ファームウェア本体はベンダー著作物なので repo には入れず、
// 使う人が自分のドライバから抽出する。
//
// 格納の変換は 2 系統ある（符号化の向きが逆）。
//   - 系統 A: AES-128-ECB で暗号化した後に各バイト +1（Mac のローダーと
//     Quixun の Windows ローダーがこの系統）。
//   - 系統 B: 各バイト +1 の後に AES-128-ECB で暗号化（I-O DATA と
//     PLEX の Windows ローダー）。
//
// 置き場所はファイルの形式で決まる。
//   - Mac のローダー（AsicenUsbLoader）: イメージはシンボル _FirmBin、
//     起動アドレスは _FirmwareStartAddr の格納値。
//   - Windows のローダー（AS11Loader 系 .sys）: 起動アドレスはイメージの
//     8 バイト前に格納された 2 バイト。1 つのファイルに複数の版が
//     入っていることがある。
//
// どちらの形式でも、復号したイメージは 0x4000 バイトで、
// 0x0c00..0x2000 と 0x2400..0x2800 が 0 で埋まっている（穴）。
package fwextract

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// aesKey はローダーの格納に使われる AES-128 の鍵（公開資料で知られている値）。
var aesKey = []byte{0x27, 0x78, 0x83, 0xa7, 0x07, 0xd7, 0x48, 0xed,
	0x8e, 0x12, 0xab, 0xfb, 0x89, 0xcc, 0xbd, 0x77}

const imageSize = 0x4000

var holes = [...]struct{ start, end int }{
	{0x0c00, 0x2000},
	{0x2400, 0x2800},
}

// Result は抽出したファームウェア。
type Result struct {
	Image  []byte // 復号済みの 0x4000 バイト
	Index  uint16 // 起動アドレス
	Digest string // SHA-256（16 進）
	Kind   string // "mac-kext" または "windows-sys"
}

func newResult(image []byte, index uint16, kind string) *Result {
	sum := sha256.Sum256(image)
	return &Result{Image: image, Index: index, Digest: hex.EncodeToString(sum[:]), Kind: kind}
}

// validate はイメージの大きさと穴を確認する。
func validate(image []byte) error {
	if len(image) != imageSize {
		return fmt.Errorf("ファームウェアの大きさが %#x；%#x が要る", len(image), imageSize)
	}
	for _, hole := range holes {
		for offset := hole.start; offset < hole.end; offset++ {
			if image[offset] != 0 {
				return fmt.Errorf("ファームウェアの %#04x にデータがある；穴 %#04x..%#04x は 0 のはず", offset, hole.start, hole.end)
			}
		}
	}
	return nil
}

func aesBlock() cipher.Block {
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		panic(err)
	}
	return block
}

// decodeMac は Mac 形式の格納を戻す: 各バイト −1 の後に AES 復号。
func decodeMac(stored []byte) []byte {
	out := make([]byte, len(stored))
	for i, b := range stored {
		out[i] = b - 1
	}
	block := aesBlock()
	for offset := 0; offset+16 <= len(out); offset += 16 {
		block.Decrypt(out[offset:offset+16], out[offset:offset+16])
	}
	return out
}

// decodeWindows は Windows 形式の格納を戻す: AES 復号の後に各バイト −1。
func decodeWindows(stored []byte) []byte {
	out := make([]byte, len(stored))
	copy(out, stored)
	block := aesBlock()
	for offset := 0; offset+16 <= len(out); offset += 16 {
		block.Decrypt(out[offset:offset+16], out[offset:offset+16])
	}
	for i := range out {
		out[i]--
	}
	return out
}

// --- Mach-O（32 ビット、i386 のオブジェクト／実行ファイル） ---

type machoSection struct {
	addr   uint32
	offset uint32
}

type machoSymbol struct {
	name  string
	sect  uint8 // 1 始まり。0 は未定義
	value uint32
}

// parseMachO はセクション一覧とシンボル表を読む。
func parseMachO(data []byte) ([]machoSection, []machoSymbol, error) {
	if len(data) < 28 {
		return nil, nil, fmt.Errorf("Mach-O には短すぎる")
	}
	if magic := binary.LittleEndian.Uint32(data); magic != 0xfeedface {
		return nil, nil, fmt.Errorf("Mach-O 32 ビットではない（magic %#08x）", magic)
	}
	ncmds := binary.LittleEndian.Uint32(data[16:])
	var sections []machoSection
	var symoff, nsyms, stroff, strsize uint32
	offset := 28
	for i := uint32(0); i < ncmds; i++ {
		if offset+8 > len(data) {
			return nil, nil, fmt.Errorf("Mach-O のロードコマンドが切れている")
		}
		cmd := binary.LittleEndian.Uint32(data[offset:])
		cmdsize := binary.LittleEndian.Uint32(data[offset+4:])
		if cmdsize < 8 || offset+int(cmdsize) > len(data) {
			return nil, nil, fmt.Errorf("Mach-O のロードコマンドの大きさがおかしい")
		}
		switch cmd {
		case 0x1: // LC_SEGMENT
			if cmdsize < 56 {
				return nil, nil, fmt.Errorf("LC_SEGMENT が短い")
			}
			nsects := binary.LittleEndian.Uint32(data[offset+48:])
			for s := uint32(0); s < nsects; s++ {
				so := offset + 56 + int(s)*68
				if so+68 > offset+int(cmdsize) {
					return nil, nil, fmt.Errorf("Mach-O のセクションが切れている")
				}
				sections = append(sections, machoSection{
					addr:   binary.LittleEndian.Uint32(data[so+32:]),
					offset: binary.LittleEndian.Uint32(data[so+40:]),
				})
			}
		case 0x2: // LC_SYMTAB
			if cmdsize < 24 {
				return nil, nil, fmt.Errorf("LC_SYMTAB が短い")
			}
			symoff = binary.LittleEndian.Uint32(data[offset+8:])
			nsyms = binary.LittleEndian.Uint32(data[offset+12:])
			stroff = binary.LittleEndian.Uint32(data[offset+16:])
			strsize = binary.LittleEndian.Uint32(data[offset+20:])
		}
		offset += int(cmdsize)
	}
	if symoff == 0 || nsyms == 0 {
		return nil, nil, fmt.Errorf("Mach-O にシンボル表が無い")
	}
	var symbols []machoSymbol
	for i := uint32(0); i < nsyms; i++ {
		so := int(symoff) + int(i)*12
		if so+12 > len(data) {
			return nil, nil, fmt.Errorf("Mach-O のシンボルが切れている")
		}
		strx := binary.LittleEndian.Uint32(data[so:])
		var name string
		if strx < strsize && int(stroff)+int(strx) < len(data) {
			start := int(stroff) + int(strx)
			end := start
			for end < len(data) && data[end] != 0 {
				end++
			}
			name = string(data[start:end])
		}
		symbols = append(symbols, machoSymbol{
			name:  name,
			sect:  data[so+5],
			value: binary.LittleEndian.Uint32(data[so+8:]),
		})
	}
	return sections, symbols, nil
}

// symbolOffset はシンボルのファイル内オフセットを返す。
func symbolOffset(sections []machoSection, symbols []machoSymbol, name string) (int, error) {
	for _, sym := range symbols {
		if sym.name != name {
			continue
		}
		if sym.sect == 0 || int(sym.sect) > len(sections) {
			return 0, fmt.Errorf("シンボル %s のセクションがおかしい", name)
		}
		sect := sections[sym.sect-1]
		return int(sym.value-sect.addr) + int(sect.offset), nil
	}
	return 0, fmt.Errorf("シンボル %s が無い", name)
}

// ExtractMacLoader は Mac のローダー（AsicenUsbLoader）から取り出す。
func ExtractMacLoader(data []byte) (*Result, error) {
	sections, symbols, err := parseMachO(data)
	if err != nil {
		return nil, err
	}
	firmOff, err := symbolOffset(sections, symbols, "_FirmBin")
	if err != nil {
		return nil, err
	}
	addrOff, err := symbolOffset(sections, symbols, "_FirmwareStartAddr")
	if err != nil {
		return nil, err
	}
	if firmOff < 0 || firmOff+imageSize > len(data) || addrOff < 0 || addrOff+2 > len(data) {
		return nil, fmt.Errorf("ファームウェアの置き場所がファイルの外")
	}
	image := decodeMac(data[firmOff : firmOff+imageSize])
	if err := validate(image); err != nil {
		return nil, err
	}
	index := binary.LittleEndian.Uint16(data[addrOff:])
	return newResult(image, index, "mac-kext"), nil
}

// oldFirmwareSHA256 は、どのローダーにも予備として入っている古い版。
// ローダー自身はこの版を送らないので、ほかに候補があればそちらを選ぶ。
const oldFirmwareSHA256 = "d134890df91427d405ad5619588e63e3220e21f972ede18a9701fec5686b4816"

// ExtractWindowsLoader は Windows のローダー（.sys）から取り出す。
// 格納されたイメージは、穴の部分が同じ 16 バイトの繰り返しになる
// （0 が続く範囲が同じブロックの暗号文になるため）。その繰り返しを探して
// イメージの先頭を決め、復号と穴の確認で確定する。
// 格納の変換はファイルごとに系統 A／B のどちらか分からないので、
// 候補ごとに両方の復号を試す。複数の版が入っているファイルでは、
// 古い版（oldFirmwareSHA256）でない最初の候補を返す。
func ExtractWindowsLoader(data []byte) (*Result, error) {
	// 2 つ目の穴（0x2400 から 0x400 バイト）は 64 ブロックの繰り返し。
	// 32 ブロック以上の繰り返しがあれば、その 0x2400 バイト前を候補にし、
	// 復号して穴が 0 になることで確定する。イメージの先頭はファイルの
	// 16 バイト境界にあるとは限らないので、1 バイトずつ探す。
	var first *Result
	for offset := 0; offset+32 <= len(data); offset++ {
		block := data[offset : offset+16]
		if !bytes.Equal(data[offset+16:offset+32], block) {
			continue
		}
		run := 2
		for offset+(run+1)*16 <= len(data) &&
			bytes.Equal(data[offset+run*16:offset+(run+1)*16], block) {
			run++
		}
		if run >= 32 {
			start := offset - 0x2400
			if start >= 8 && start+imageSize <= len(data) {
				stored := data[start : start+imageSize]
				for _, decode := range []func([]byte) []byte{decodeWindows, decodeMac} {
					image := decode(stored)
					if validate(image) == nil {
						index := binary.LittleEndian.Uint16(data[start-8:])
						r := newResult(image, index, "windows-sys")
						if first == nil {
							first = r
						}
						if r.Digest != oldFirmwareSHA256 {
							return r, nil
						}
						break
					}
				}
			}
			offset += run*16 - 1
		}
	}
	if first != nil {
		return first, nil
	}
	return nil, fmt.Errorf("Windows ローダーの中にファームウェアが見つからない")
}

// Extract はどちらの形式か分からないドライバファイルから取り出す。
func Extract(data []byte) (*Result, error) {
	if result, err := ExtractMacLoader(data); err == nil {
		return result, nil
	}
	return ExtractWindowsLoader(data)
}

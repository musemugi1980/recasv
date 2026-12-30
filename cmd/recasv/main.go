// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

// recasv は ASICEN ASV5211 系の USB 地デジチューナー（GV-MACTV、
// QRS-UT100B）を直接操作する CLI。設計は DESIGN.md、
// 手順の根拠は GV-MACTV 調査メモ。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"recasv/internal/asv5211"
	"recasv/internal/board"
	"recasv/internal/card"
	"recasv/internal/frontend"
	"recasv/internal/fwextract"
	"recasv/internal/profile"
	"recasv/internal/stream"

	"github.com/musemugi1980/reccommon/bcas"
	"github.com/musemugi1980/reccommon/isdbt"
	"github.com/musemugi1980/reccommon/usbfs"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "fw":
		err = cmdFW(os.Args[2:])
	case "card":
		err = cmdCard(os.Args[2:])
	case "record":
		err = cmdRecord(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "未知のサブコマンド %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "エラー:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `使い方:
  recasv probe  [--firmware <path>] [--model mactv|ut100b]
  recasv fw extract <ドライバファイル> [-o <出力.bin>]
  recasv fw info <ファームウェア.bin>
  recasv card   [--firmware <path>] [--model mactv|ut100b]
  recasv record --channel <ch> [--duration <秒>] [--out <file>] [--no-bcas]
                [--firmware <path>] [--model mactv|ut100b]
  （--freq-khz <kHz> でチャンネルの代わりに中心周波数を直接指定できる）`)
}

// deviceFlags は機器を開くサブコマンド共通のフラグ。
type deviceFlags struct {
	firmware string
	model    string
}

func addDeviceFlags(fs *flag.FlagSet, f *deviceFlags) {
	fs.StringVar(&f.firmware, "firmware", "", "ファームウェアの .bin（cold の機器に送る）")
	fs.StringVar(&f.model, "model", "", "機種の指定（mactv|ut100b）。省略時は warm の ID で判定")
}

// openDevice は warm の機器を開く。cold しか無ければファームウェアを送って
// warm を待つ。返した Board は呼び出し側が Close する。
func openDevice(f *deviceFlags) (*board.Board, error) {
	var hint *profile.Profile
	if f.model != "" {
		p, ok := profile.ByName(f.model)
		if !ok {
			return nil, fmt.Errorf("未知の機種 %q（mactv|ut100b）", f.model)
		}
		hint = p
	}
	// warm を探す（指定機種があればそれだけ）。
	candidates := profile.All()
	if hint != nil {
		candidates = []*profile.Profile{hint}
	}
	for _, prof := range candidates {
		paths, err := usbfs.Find(prof.WarmID)
		if err != nil {
			return nil, err
		}
		if len(paths) > 0 {
			return board.OpenWarm(paths[0], prof)
		}
	}
	// cold にファームウェアを送る。
	coldPaths, err := usbfs.Find(profile.ColdID)
	if err != nil {
		return nil, err
	}
	if len(coldPaths) == 0 {
		return nil, fmt.Errorf("機器が見つからない（cold %s も warm も無い）", profile.ColdID)
	}
	fwPath := f.firmware
	if fwPath == "" {
		fwPath = asv5211.FirmwareFile
	}
	if err := board.UploadFirmware(coldPaths[0], fwPath); err != nil {
		return nil, err
	}
	// warm は EEPROM が決めるので、候補すべてを待つ。
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, prof := range candidates {
			paths, err := usbfs.Find(prof.WarmID)
			if err != nil {
				return nil, err
			}
			if len(paths) > 0 {
				return board.OpenWarm(paths[0], prof)
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("ファームウェアを送ったが warm の機器が現れない")
}

// boot はフロントエンドの初期化と ASIC の立ち上げを行い、周期処理を始める。
func boot(b *board.Board) (frontend.Frontend, error) {
	fe, err := frontend.New(b)
	if err != nil {
		return nil, err
	}
	if err := fe.Init(); err != nil {
		return nil, fmt.Errorf("フロントエンドの初期化: %w", err)
	}
	if b.Profile.Frontend == profile.FrontendMJ110 {
		if err := b.ResetASIC(); err != nil {
			return nil, err
		}
	}
	b.CardAddr = fe.CardAddr()
	b.StartKeepalive()
	return fe, nil
}

// openCard は内蔵カードをリセットし、INT の初期値を読む。
func openCard(b *board.Board) (*card.Reader, *bcas.CardInit, error) {
	reader := card.NewReader(b.Bridge(), b.CardAddr)
	reader.Log = os.Stderr
	if err := reader.Reset(); err != nil {
		return nil, nil, err
	}
	resp, err := reader.Transmit(bcas.INTAPDU)
	if err != nil {
		return nil, nil, fmt.Errorf("INT（90 30）: %w", err)
	}
	init, err := bcas.ParseINT(resp)
	if err != nil {
		return nil, nil, err
	}
	return reader, &init, nil
}

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	var df deviceFlags
	addDeviceFlags(fs, &df)
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := openDevice(&df)
	if err != nil {
		return err
	}
	defer b.Close()
	b.Log = os.Stderr

	info, err := b.CustomerInfo()
	if err != nil {
		return fmt.Errorf("GetCusInfo: %w", err)
	}
	fmt.Printf("機種: %s（warm %s）\n", b.Profile.Name, b.Profile.WarmID)
	fmt.Printf("GetCusInfo: VID %04x / PID %04x、文字列 %q\n",
		info.VendorID, info.ProductID, strings.Trim(info.BoardName, " \x00"))

	fe, err := boot(b)
	if err != nil {
		return err
	}
	defer fe.Close()
	v, ok, err := b.Bridge().RegRead(b.CardAddr, 0x09)
	if err != nil || !ok {
		return fmt.Errorf("ASIC の版の読み出し: ok=%v err=%v", ok, err)
	}
	fmt.Printf("ASIC: アドレス %#02x、版 %#02x\n", b.CardAddr, v)
	fmt.Println("probe 成功")
	return nil
}

func cmdCard(args []string) error {
	fs := flag.NewFlagSet("card", flag.ContinueOnError)
	var df deviceFlags
	addDeviceFlags(fs, &df)
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := openDevice(&df)
	if err != nil {
		return err
	}
	defer b.Close()
	b.Log = os.Stderr

	fe, err := boot(b)
	if err != nil {
		return err
	}
	defer fe.Close()

	reader, init, err := openCard(b)
	if err != nil {
		return err
	}
	fmt.Printf("ATR: %x\n", reader.ATR)
	fmt.Printf("INT: CA システム ID %#04x\n", init.CASystemID)
	resp, err := reader.Transmit(bcas.CardInfoAPDU)
	if err != nil {
		return fmt.Errorf("カード情報（90 32）: %w", err)
	}
	if info, err := bcas.ParseCardInfo(resp); err == nil {
		for _, id := range info.IDs {
			fmt.Printf("カード番号: %012x\n", id)
		}
	} else {
		fmt.Printf("カード情報の応答: %x\n", resp)
	}
	return nil
}

func cmdRecord(args []string) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	var df deviceFlags
	addDeviceFlags(fs, &df)
	channel := fs.Int("channel", 0, "UHF チャンネル（13〜62）")
	freqKHz := fs.Int("freq-khz", 0, "中心周波数（kHz）の直接指定")
	duration := fs.Float64("duration", 10, "録画時間（秒）。0 で Ctrl-C まで")
	outPath := fs.String("out", "-", "出力先（- で標準出力）")
	noBCAS := fs.Bool("no-bcas", false, "B25 の解除をしない（DES を外しただけの TS）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *channel == 0 && *freqKHz == 0 {
		return fmt.Errorf("--channel か --freq-khz が要る")
	}
	freq := *freqKHz
	if freq == 0 {
		f, err := isdbt.UHFChannelFreqKHz(*channel)
		if err != nil {
			return err
		}
		freq = int(f)
	}

	b, err := openDevice(&df)
	if err != nil {
		return err
	}
	defer b.Close()
	b.Log = os.Stderr

	fe, err := boot(b)
	if err != nil {
		return err
	}
	defer fe.Close()

	if err := fe.Tune(freq); err != nil {
		return fmt.Errorf("選局: %w", err)
	}
	if err := fe.WaitLock(10 * time.Second); err != nil {
		return fmt.Errorf("ロック待ち: %w", err)
	}
	if cnr, err := fe.CNR(); err == nil {
		fmt.Fprintf(os.Stderr, "ロックした（C/N %.1f dB、%d kHz）\n", cnr, freq)
	}

	var out *os.File
	if *outPath == "-" {
		out = os.Stdout
	} else {
		f, err := os.Create(*outPath)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}

	opts := stream.Options{NoBCAS: *noBCAS, Log: os.Stderr}
	if !*noBCAS {
		reader, init, err := openCard(b)
		if err != nil {
			return fmt.Errorf("カードの用意: %w", err)
		}
		opts.Card = reader
		opts.CardInit = init
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*duration*float64(time.Second)))
		defer cancel()
	}
	stats, err := stream.Record(ctx, b, fe, out, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "受信: %d パケット（%d バイト）、同期外れ %d、TEI %d、連続性エラー %d、解除 %d\n",
		stats.Packets, stats.Bytes, stats.SyncLosses, stats.TEIErrors, stats.ContinuityErrors, stats.Descrambled)
	return nil
}

func cmdFW(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("fw の下に extract か info が要る")
	}
	switch args[0] {
	case "extract":
		fs := flag.NewFlagSet("fw extract", flag.ContinueOnError)
		outPath := fs.String("o", asv5211.FirmwareFile, "出力先の .bin")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return fmt.Errorf("ドライバファイルが 1 つ要る")
		}
		data, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		result, err := fwextract.Extract(data)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, result.Image, 0o644); err != nil {
			return err
		}
		fmt.Printf("抽出した（%s）: SHA-256 %s、起動アドレス %#04x → %s\n",
			result.Kind, result.Digest, result.Index, *outPath)
		return nil
	case "info":
		if len(args) != 2 {
			return fmt.Errorf("ファームウェアの .bin が 1 つ要る")
		}
		fw, err := asv5211.ReadFirmware(args[1])
		if err != nil {
			return err
		}
		fmt.Printf("SHA-256 %s\n", fw.Digest())
		if fw.Known {
			fmt.Printf("既知の版: 起動アドレス %#04x（%s）\n", fw.Index, fw.Description)
		} else {
			fmt.Println("未知の版（起動アドレスは分からない）")
		}
		return nil
	}
	return fmt.Errorf("未知の fw サブコマンド %q", args[0])
}

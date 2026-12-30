// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

// recasv は ASICEN ASV5211 系の USB 地デジチューナー（GV-MACTV、
// QRS-UT100B）を直接操作する CLI。設計は DESIGN.md、
// 手順の根拠は GV-MACTV 調査メモ。
package main

import (
	"context"
	"encoding/hex"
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
	"recasv/internal/seed"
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
	case "seed":
		err = cmdSeed(os.Args[2:])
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
  recasv probe  [--firmware <path>] [--model mactv|ut100b|hz2w] [--tuner 0|1]
  recasv fw extract <ドライバファイル> [-o <出力.bin>]
  recasv fw info <ファームウェア.bin>
  recasv card   [--firmware <path>] [--model mactv|ut100b|hz2w]
  recasv record --channel <ch> [--duration <秒>] [--out <file>] [--no-bcas]
                [--firmware <path>] [--model mactv|ut100b|hz2w] [--tuner 0|1]
                [--seed a|b|c]（HZ2W のみ、既定 b）
  recasv seed   [--input2 <hex>] [--tgt39 <hex>|auto] [--row <行>]
                （HZ2W の解除シードのホスト側計算）
  （--freq-khz <kHz> でチャンネルの代わりに中心周波数を直接指定できる）`)
}

// deviceFlags は機器を開くサブコマンド共通のフラグ。
type deviceFlags struct {
	firmware string
	model    string
	tuner    int
}

func addDeviceFlags(fs *flag.FlagSet, f *deviceFlags) {
	fs.StringVar(&f.firmware, "firmware", "", "ファームウェアの .bin（cold の機器に送る）")
	fs.StringVar(&f.model, "model", "", "機種の指定（mactv|ut100b|hz2w）。省略時は warm の ID で判定")
	fs.IntVar(&f.tuner, "tuner", 0, "チューナー系統（0 か 1）。2 系統ある機種（HZ2W）でだけ使う")
}

// openDevice は warm の機器を開く。cold しか無ければファームウェアを送って
// warm を待つ。返した Board は呼び出し側が Close する。
func openDevice(f *deviceFlags) (*board.Board, error) {
	if f.tuner != 0 && f.tuner != 1 {
		return nil, fmt.Errorf("--tuner は 0 か 1（%d）", f.tuner)
	}
	var hint *profile.Profile
	if f.model != "" {
		p, ok := profile.ByName(f.model)
		if !ok {
			return nil, fmt.Errorf("未知の機種 %q（mactv|ut100b|hz2w）", f.model)
		}
		hint = p
	}
	open := func(path string, prof *profile.Profile) (*board.Board, error) {
		b, err := board.OpenWarm(path, prof)
		if err != nil {
			return nil, err
		}
		b.Tuner = f.tuner
		return b, nil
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
			return open(paths[0], prof)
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
				return open(paths[0], prof)
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("ファームウェアを送ったが warm の機器が現れない")
}

// boot はフロントエンドの初期化と ASIC の立ち上げを行い、周期処理を始める。
// HZ2W は基板の起動（BootHZ2W、keepalive 開始まで）→ フロントエンドの
// 初期化の順（rechz2w と同じ）。
func boot(b *board.Board) (frontend.Frontend, error) {
	if b.Profile.Frontend == profile.FrontendHZ2W {
		if err := b.BootHZ2W(); err != nil {
			return nil, err
		}
		fe, err := frontend.New(b)
		if err != nil {
			return nil, err
		}
		if err := fe.Init(); err != nil {
			return nil, fmt.Errorf("フロントエンドの初期化: %w", err)
		}
		return fe, nil
	}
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

	if b.Profile.Frontend == profile.FrontendHZ2W {
		return cardHZ2W(b)
	}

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

// cardHZ2W は HZ2W のカード（ASIE5606B、スロットは 0x4a 側）の確認をする。
func cardHZ2W(b *board.Board) error {
	c := card.NewHZ2WCard(b.Bridge(), 0x4a, 0x11)
	c.Log = os.Stderr
	atr, err := c.PowerOn()
	if err != nil {
		return fmt.Errorf("カードの電源投入: %w", err)
	}
	fmt.Printf("ATR: % x\n", atr)
	if _, err := c.IFSRequest(); err != nil {
		return fmt.Errorf("IFS 要求: %w", err)
	}
	resp, err := c.CardInfo()
	if err != nil {
		return fmt.Errorf("カード情報の問い合わせ: %w", err)
	}
	fmt.Printf("カード情報の応答: % x\n", resp)
	info, err := c.GetSystemKey()
	if err != nil {
		return fmt.Errorf("INT（90 30）: %w", err)
	}
	fmt.Printf("INT: カード ID %012x\n", info.CardID)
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
	seedName := fs.String("seed", "b", "HZ2W の解除シード（a: coax、b: 全部 0、c: 観測シード）。HZ2W 以外では使わない")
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

	if hz, ok := fe.(*frontend.HZ2W); ok {
		return recordHZ2W(b, hz, freq, *duration, *outPath, *noBCAS, *seedName)
	}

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

// recordHZ2W は HZ2W の録画。カードのセッション確立（電源投入・IFS・
// カード情報）までをここで行い、解除以降は stream.RecordHZ2W が受け持つ
// （ベンダーの順序のため、選局もそちらで行う）。
// カードは 0x4a 側にしかないため、チューナー 1 は MULTI2 なしで録画する。
func recordHZ2W(b *board.Board, fe *frontend.HZ2W, freqKHz int, duration float64, outPath string, noBCAS bool, seedName string) error {
	sd, err := stream.LookupSeed(seedName)
	if err != nil {
		return err
	}
	starter := stream.NewStarter(b.Bridge(), fe.CardAddr())
	starter.Channel = uint8(fe.Tuner)
	starter.Log = os.Stderr
	starter.CardAddrs = []byte{0x4a, 0x4c}

	var cardObj *card.HZ2WCard
	switch {
	case fe.Tuner == 1:
		fmt.Fprintln(os.Stderr, "チューナー 1 はカードが無いため、MULTI2 の解除なしで録画する。")
	case noBCAS:
		// カードの電源投入自体をしない（rechz2w の --no-card-init と同じ）。
	default:
		c := card.NewHZ2WCard(b.Bridge(), 0x4a, 0x11)
		c.Log = os.Stderr
		atr, err := c.PowerOn()
		if err != nil {
			return fmt.Errorf("カードの電源投入: %w", err)
		}
		fmt.Fprintf(os.Stderr, "ATR: % x\n", atr)
		if _, err := c.IFSRequest(); err != nil {
			return fmt.Errorf("IFS 要求: %w", err)
		}
		if _, err := c.CardInfo(); err != nil {
			return fmt.Errorf("カード情報の問い合わせ: %w", err)
		}
		cardObj = c
	}

	var out *os.File
	if outPath == "-" {
		out = os.Stdout
	} else {
		f, err := os.Create(outPath)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(duration*float64(time.Second)))
		defer cancel()
	}
	stats, err := stream.RecordHZ2W(ctx, b, fe, starter, freqKHz, out, stream.HZ2WOptions{
		Seed: sd, Card: cardObj, NoBCAS: noBCAS, Log: os.Stderr,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "受信: %d パケット（%d バイト）、同期外れ %d、TEI %d、連続性エラー %d、解除 %d\n",
		stats.Packets, stats.Bytes, stats.SyncLosses, stats.TEIErrors, stats.ContinuityErrors, stats.Descrambled)
	return nil
}

// cmdSeed は HZ2W の解除シードをホスト側で計算して表示する
// （rechz2w の seed サブコマンドと同じ）。--tgt39 auto のときだけ
// デバイスを開いて GetCusInfo から target+0x3e39 を読む。
func cmdSeed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	var df deviceFlags
	addDeviceFlags(fs, &df)
	input2Hex := fs.String("input2", hex.EncodeToString(seed.DefaultInput2[:]), "32B 入力の後半 16B（32 hex 文字）")
	tgt39Hex := fs.String("tgt39", hex.EncodeToString(seed.DefaultTgt39[:]), "target+0x3e39 の 8B（16 hex 文字）または auto")
	row := fs.String("row", "all", "table1:1 / table1:63 / table2:1 / table2:63 / all")
	if err := fs.Parse(args); err != nil {
		return err
	}
	parseHex := func(s string, n int, name string) ([]byte, error) {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != n {
			return nil, fmt.Errorf("%s は %d バイトの 16 進文字列で指定すること", name, n)
		}
		return b, nil
	}
	input2b, err := parseHex(*input2Hex, 16, "--input2")
	if err != nil {
		return err
	}
	var input2 [16]byte
	copy(input2[:], input2b)
	var tgt39 [8]byte
	if *tgt39Hex == "auto" {
		b, err := openDevice(&df)
		if err != nil {
			return err
		}
		defer b.Close()
		info, err := b.CustomerInfo()
		if err != nil {
			return err
		}
		if len(info.Raw) < 0x39 {
			return fmt.Errorf("GetCusInfo の 58 バイトが読めていない")
		}
		copy(tgt39[:], info.Raw[0x31:0x39])
		fmt.Fprintf(os.Stderr, "--tgt39 auto: GetCusInfo の 0x31–0x38 を使う（%x）。\n", tgt39)
	} else {
		tb, err := parseHex(*tgt39Hex, 8, "--tgt39")
		if err != nil {
			return err
		}
		copy(tgt39[:], tb)
	}
	var rows []string
	if *row == "all" {
		rows = seed.RowNames()
	} else {
		rows = []string{*row}
	}
	cands, err := seed.Candidates(input2, tgt39, rows)
	if err != nil {
		return err
	}
	for _, c := range cands {
		fmt.Printf("[%s] d1in=%x\n", c.Row, c.D1Input)
		fmt.Printf("  digest1=%x\n", c.Digest1)
		fmt.Printf("  digest2=%x\n", c.Digest2)
		fmt.Printf("  digest3=%x\n", c.Digest3)
		fmt.Printf("  seed   =%x\n", c.Seed)
		fmt.Printf("  f      =%x  g=%x\n", c.F, c.G)
		if c.Seed == seed.ObservedSeed {
			fmt.Printf("  ※ 観測シード（%x）と一致\n", seed.ObservedSeed)
		}
	}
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

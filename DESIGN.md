# recasv 設計

ASICEN ASV5211 ブリッジを使う USB 地デジチューナーを、Linux の usbfs から
直接操作して録画する CLI。px4_drv への実装に先立つ、rec シリーズ側の実装。

根拠資料は GV-MACTV 調査メモ（GV-MACTV 調査メモ最終形、v2 込み）。
手順と値はすべて実機で確認されたものを使う。

## 対象機種

第 1 段（この実装）:

| 機種 | warm ID | ASIC アドレス | フロントエンド |
|---|---|---|---|
| GV-MACTV | 04bb:0523 | 0x48 | Sony SMT-MJ110（復調 0x30） |
| Quixun QRS-UT100B | 3275:7020 | 0x4a | TC90522 系復調（0x20）＋チューナー |
| GV-MVP/HZ2W | 04bb:0526 | 0x4a／0x4c | 2 系統（復調 0x30／0x34、生 I2C 0xf0 経由） |

将来（プロファイル追加で対応予定）: PLEX PX-S3U 系
（0b06:0001/0003/0004/0005/0006）。

HZ2W は輸送も手順も他機種と大きく違う（生 I2C、電源チップ、10B 書き込み、
解除ラウンドとシード、5606B 方式のカード）ため、専用の実装を分けてある
（frontend.HZ2W、card.HZ2WCard、stream.Starter／RecordHZ2W）。
手順は rechz2w で実機確認済みのものの移植で、recasv でも 2026-12-30 に
実機確認済み（両チューナー、解除・MULTI2・映像ヘッダまで）。
record の --seed calc（計算シードの試行）は未対応。
周期処理の要求 0x22 は全機種 wLength=1 で送る（HZ2W でも wLength=2 では
録画のたびに STALL が出たため）。

cold ID は全機種共通 1738:5211 で、ディスクリプターでは機種を判別できない。
機種は warm の ID で決まる。ファームウェアの版は機種ではなく版で決まる
（起動アドレスは版ごとに異なる）。

## ファームウェア

ベンダー著作物のため repo には入れない。手元の公式ドライバから抽出する
サブコマンド `fw` を用意する。

- Mac（GV-MACTV）: IODataLoader.kext の AsicenUsbLoader から。
  格納形式は AES-128-ECB 暗号化の後に各バイト +1。復号は逆順。
  イメージは _FirmBin、起動アドレスは _FirmwareStartAddr の格納値。
  検証済み: SHA-256 201cc078…、起動 0x538d。
- Windows（UT100B/HZ2W/PLEX）: AS11Loader 系 .sys から。
  格納形式は 2 系統あり、ローダーごとに違う: I-O DATA／PLEX 系は
  各バイト +1 の後に AES-128-ECB 暗号化、Quixun（ROBRO Origin）は
  Mac と同じく暗号化の後に +1。抽出では両方の復号を試し、穴パターンで
  確定する。1 ファイルに複数の版が入っていることがあり、その場合は
  ローダーが送らない古い版（d134890d…）を避けて最初の候補を返す。
  起動アドレスはイメージの 8 バイト前の 2 バイト。
  検証済み: HZ2W 39428b36…（0x5583）、UT100B 1f70eb59…（0x5399）。
- 抽出後は穴パターン（0x0c00–0x2000／0x2400–0x2800 が 0）で検証し、
  既知の版ならハッシュで起動アドレスを確定する。未知の版は送らない。
- AES 鍵は Windows ローダーと共通の公開済みの値を使う。

## 起動から TS までの手順（GV-MACTV、実証済み）

1. cold にファームウェアを送信（0xab×3＋0xac×1、wIndex=起動アドレス）→ warm で再列挙
2. FE 電源 GPIO 列 → FE 初期化（復調表×2、チューナー表）
3. ASIC のリセットパルス（GPIO mask 0x11: ff→50ms→00→50ms→ff→100ms）
   → 要求 0x23（wValue=ASIC アドレス）→ 要求 0x21（0x0100）
   → ASIC reg 0x09 = 0x06 を確認
   （GPIO bit4 が ASIC のリセット線で Low 有効。FE 電源列が bit4 を Low に
   するので、パルスで High に戻ることが応答の条件）
4. 周期処理を開始（ASIC reg 0x04 読みを 437.5ms ごと、要求 0x22 を約 6 秒ごと）。
   止めると約 25 秒で機器が USB から消える
5. 選局（MJ110: セレクタ 0x1c=0x3a、PLL は reg 0x14=下位／0x15=上位、
   V = (kHz×64+500)/1000 系。ch27 → 35657）→ ロック待ち
   （判定: (0x80 & 0x28)==0 かつ (0xb0 & 0x0f) > 7）
6. ASIC reg 0x05 = 0x81
7. ASIC reg 0x10〜0x1f に 0 をガード付き（要求 0x1a＋0x1c）で書く
8. EP 0x81 に URB を張り、フィルタ経路（0x04 表読み → 0x09 リセット →
   150ms → 0x05 インデックス付き×3）→ 要求 0x06 で開始（0x07 は停止）
9. TS は ASIC がかけた DES が乗っているので、ホスト側で外す
   （UT100B の固定鍵。asie5606 の stream_cipher と同じ処理）
10. B25 の解除は内蔵カードの ECM → MULTI2（reccommon/bcas＋multi2）。
    --no-bcas で解除なし（DES を外しただけの TS）も選べる

UT100B の手順は recfriio の ut100b 実装に従う（復調 0x20 の初期化表、
電源 GPIO 列、カードは 0x5a→0x4a の順に探す、reg 0x05 は DES の版で 0x80、
0x10〜0x1f への 0 書き込みは通常書き込み）。

## 構成

- internal/asv5211: ブリッジのベンダー要求、ファームウェア検証・送信
  （rechz2w の同名パッケージが土台）
- internal/fwextract: 公式ドライバからのファームウェア抽出
- internal/profile: 機種プロファイル（warm ID、ASIC アドレス、FE 種別）
- internal/board: warm を開く、起動、周期処理、終了
- internal/frontend: 機種ごとの FE 初期化・選局・ロック・C/N
- internal/card: ASIE5606 の内蔵 B-CAS スロット（recfriio の asie5606 が土台。
  bcas.Transport として使える）
- internal/stream: フィルタ開始、DES 除去、ECM/MULTI2 解除、録画ループ
- internal/multi2: MULTI2 暗号（rechz2w から）
- cmd/recasv: probe / fw / card / record

## CLI（reccommon の流儀）

- `recasv probe [--firmware <path>]` : cold ならファームを送り、warm の情報と
  ASIC・FE の状態を表示
- `recasv fw extract <ドライバファイル> [-o <出力>]` : ファームウェアを抽出して検証
- `recasv card` : 内蔵カードの ATR とカード情報を表示
- `recasv record --channel <ch> [--duration <秒>] [--out <file>] [--no-bcas]`
  既定は duration 10 秒、out は標準出力。"--freq-khz" での直接指定も可

## ライセンスと出典

- 土台にした公開実装: rechz2w（MIT、 musemugi1980）、recfriio（MIT／
  BSD-2-Clause、waya0125 ほか）、reccommon（MIT）
- ファームウェア本体は同梱しない（上記の抽出方式）

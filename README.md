# recasv

ASICEN ASV5211 ブリッジを使う USB 地デジチューナーを、Linux の usbfs から
直接操作して録画する CLI です。

## 対応機種

| 機種 | warm の USB ID | 状態 |
|---|---|---|
| I-O DATA GV-MACTV（初代 m2TV） | 04bb:0523 | 実機確認済み |
| Quixun QRS-UT100B | 3275:7020 | recfriio の実績ある手順で実装 |
| I-O DATA GV-MVP/HZ2W | 04bb:0526 | 実機確認済み（2 系統とも） |

将来の追加予定: PLEX PX-S3U 系（プロファイル追加で対応する
構造になっています）。

HZ2W は 2 系統あり、`--tuner 0|1` で選びます（カードは 0 系統目側のみ）。
録画の解除シードは `--seed a|b|c`（既定 b）で、`recasv seed` で
ホスト側計算の候補も確認できます。

## ファームウェア

ファームウェアはベンダー著作物のため同梱していません。手元の公式ドライバ
から抽出してください。

```sh
# Mac のドライバ（GV-MACTV）: IODataLoader.kext の AsicenUsbLoader から
recasv fw extract -o asv5211-firmware.bin AsicenUsbLoader

# Windows のドライバ（UT100B/HZ2W 系）: AS11Loader 系 .sys から
recasv fw extract -o asv5211-firmware.bin IODATA_AS11Loader.sys
```

抽出したファームウェアは、穴パターンの検証と、既知の版であれば
SHA-256 による起動アドレスの確定を通ったものだけを使います。

## 使い方

```sh
# 機器の確認（cold の機器にはファームウェアを送ります）
recasv probe --firmware asv5211-firmware.bin

# 内蔵 B-CAS カードの確認
recasv card --firmware asv5211-firmware.bin

# 録画（27 チャンネル、10 秒、標準出力へ。B25 の解除込み）
recasv record --channel 27 --firmware asv5211-firmware.bin > out.ts

# 解除なし（ASIC の DES を外しただけの TS）
recasv record --channel 27 --no-bcas --firmware asv5211-firmware.bin > out.ts
```

設計と根拠は [DESIGN.md](DESIGN.md) を参照してください。

## ライセンス

MIT（リポジトリの LICENSE 参照）。ただし次の部分は各元のライセンスに従います。

- internal/frontend/ut100b.go の手順と値: recfriio 由来
  （BSD-2-Clause AND MIT、ファイル冒頭に全文）
- internal/multi2: arib25 の multi2.c 由来（arib25-LICENSE.txt）
- internal/card、internal/stream の一部: waya0125/recfriio（MIT）

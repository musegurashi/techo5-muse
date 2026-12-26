# Echo Spot（第1世代）techo5-muse 導入・AI実行手順書

**この文書は、AIエージェントが読み、そのまま実行するための手順書である。**
人間向けの解説は Zenn 記事「Echo Spot（2017年製）に Linux を入れて、自分の Muse が住むガジェットにする導入手順」を参照すること。本書はコマンドの実物・期待される出力・失敗時の分岐を正本とする。

- 対象機種: Echo Spot 第1世代（型番 `VN94DQ`、コード名 `rook`）のみ。他機種には使えない。
- 基準コミット: 本書は techo5-muse のコミット `fcfea2e4dd3f66c36443dbfe4c55686530c5d8b5`（2026-12-26 時点の GitHub `main` 先端）の内容で検証した。異なるコミットで実行する場合は、スクリプトの引数仕様が変わっていないか差分を確認してから進むこと。
- 実績: 本書の手順は実機1台（Fire OS 5.5.6.9）で 2026-12-20〜2026-12-26 に実施し、導入・ペアリング・恒常化まで完了した記録に基づく。

## 停止条件（1つでも該当したら、その場で中止し、先へ進まない）

1. 本体底面の型番が `VN94DQ` でない、または `fastboot getvar all` の `product` が `ROOK` でない。
2. Fire OS のバージョンが amonet-rook 対応の 3 版（`5.5.6.9` / `5.5.5.2` / `5.5.3.4`）のいずれでもない。**作業開始までシステムアップデートをしてはいけない**（バージョンが変わるとアンロックできなくなる場合がある）。
3. ケーブル交換・USB ポート変更をしても、ホスト PC から端末が一切見えない（`fastboot devices` / `adb devices` の両方で無表示）。
4. LineageOS ZIP の SHA-256 が添付 `.sha256sum` ファイルの値と一致しない（再ダウンロードしても一致しない場合）。
5. STEP 2 のバックアップで、TECHO5 用の `expdb.img` / `lk.img` / `recovery.img` / `system.img` のいずれかが md5 照合を通らないまま残る。
6. 書き込み処理の最中に電源・ケーブルの異常（抜けかけ、給電断）が起きた。この場合は**ケーブルと電源に触らず**、状況を記録して人間の判断を仰ぐ。
7. 本体から異臭・異常な発熱など物理的な異常が出た。
8. インストーラが想定外の状態（既存スロットストア検出など）で停止した。
9. アンロック（STEP 1）の試行を 30 分程度続けても TWRP が表示されない。力づくで別手順に進まず、Linux ライブ USB 方式を別途検討する。

その他の前提:

- 純正 Alexa 機能は使えなくなり、メーカー保証も対象外になる。アンロックは GPT 変更と RPMB ゼロ化を伴う不可逆な変更で、**userdata は消える前提**で進める。完全な工場出荷状態への復旧保証はない。
- 作業中は純正電源アダプターで常時給電する。書き込み中の電源喪失は文鎮化の主因。
- 人間の作業が必要な箇所（本体のボタン操作、画面のタップ、SDK トークンの発行・貼り付け）は各 STEP に明記した。エージェントはその箇所で人間に依頼し、完了報告を受けてから次へ進む。
- **秘密情報を扱う規則**: SDK トークン（`mgst_` で始まる）、Home Assistant キー、Wi-Fi パスフレーズの実値を、チャット・記事・コミット・ログファイルに転記しない。バックアップ一式（シリアル番号と工場データを含む）も GitHub 等の外部に上げない。

## 変数定義（冒頭で確定し、以後はこの名前を使う）

| 変数 | 意味 | 例・備考 |
|---|---|---|
| `WORKDIR` | ホスト PC 側の作業ディレクトリ | 実績: Mac mini の `~/nana-work/echo-spot-install/` |
| `SERIAL` | 端末のシリアル番号（`fastboot devices` / `adb devices` の表示） | バックアップの保存先 `backups/<SERIAL>/` に使う |
| `SPOT_NAME` | 端末名（英字にする。画面フォントに日本語字形が無く、日本語名は「□」表示になる） | 実績: `Nana` |
| `SSH_KEY_PUB` | 端末へ登録する SSH 公開鍵のパス | インストーラの `--ssh-key` に渡す |
| `SSH_KEY_PRIV` | 上記に対応する秘密鍵のパス | ログイン時に `-i` と `IdentitiesOnly=yes` で明示する |
| `DEVICE_IP` | TECHO5 起動後の端末の IP アドレス | セットアップページは `http://<DEVICE_IP>:8181` |
| `WIFI_SSID` | 接続する Wi-Fi（**2.4GHz 帯**の SSID） | パスフレーズは変数にも書かず、人間が画面で入力する |
| `MUSE_SDK_TOKEN` | gadgets.muse.ai で発行する SDK トークン | **値はプレースホルダ `<mgst_...>` のまま扱い、実値をこの文書やログに書かない**。人間がセットアップページへ直接貼る |
| `ROOTFS_VERSION` | ビルドする rootfs の版数文字列 | 実績: `v1.4.88-muse.1`（deploy-rootfs.sh の `--version` へ渡した実績値そのものは記録に残っていないため、ここでは例として扱う） |

## 用意するもの

- Echo Spot 本体と純正電源アダプター
- **データ通信対応の micro-USB ケーブル**（充電専用ではホストから一切見えない。実績ではゲームコントローラー付属のデータ用ケーブルで解決した）
- ホスト PC（実績: Apple Silicon Mac + 現行 platform-tools。Linux でも可）
- Muse アカウントと、スマートフォンの Muse アプリ
- ソフトウェア: adb / fastboot（実績: platform-tools 37.0.3）、Python 3、firebreak（実績: 1.13.0、PyPI 配布。macOS では libusb も導入した）

入手物と正本リンク:

- LineageOS 18.1 rook v0.3: https://github.com/amazon-oss/releases/releases/tag/lineage-18.1-rook-v0.3
  - 実測 SHA-256: `2755428c124df88ffd3bc6a9c36db16bbe3b7e639883fd1092dc839ac5ae9d13`（添付 `.sha256sum` と一致）
  - **リリースノート本文のチェックサムは旧版 v0.2 の誤記**。必ず添付 `.sha256sum` ファイルの値と照合する。
- TECHO5 本体の導入は techo5-spot のインストーラ（`tools/install-spot.py`）が行う。TECHO5 公式ドキュメント `docs/getting-started.md` の「Echo Spot (1st gen)」節も併せて参照する。
- techo5-muse（本リポジトリ）: https://github.com/musegurashi/techo5-muse

---

## STEP 1: アンロック（firebreak）

XDA 配布の amonet-rook 一式を内包する firebreak（bboe/firebreak、PyPI 配布）を使う。アカウント登録なしに入手できる。

```sh
pip install firebreak        # 実績バージョン 1.13.0
```

手順:

1. 【人間】Echo Spot の天面ボタン3つ（Volume Up + Volume Down + Mute）を同時に押したまま電源を入れ、**約15秒押し続けて**画面に「=> FASTBOOT mode…」が出るまで離さない。早く離すと通常起動に戻る。画面が真っ黒でも失敗ではない。
2. ホストで接続を確認する。

```sh
fastboot devices
```

- 成功条件: `<SERIAL>` が表示される。
- 失敗分岐: 何も表示されない → まずケーブルを疑う（充電専用の可能性が最も高い）。データ用ケーブルに交換し、USB ポートも変えて再確認する。それでも見えなければ停止条件 3 に従い中止する。

3. 個体情報を控える。

```sh
fastboot getvar all
```

- 確認項目: `product: ROOK` であること（実績値の例: `unlock_status: false`、`max-download-size: 0x6d00000`）。

4. アンロックを実行する。

```sh
firebreak unlock --verbose
```

- 成功条件: 全6ステップが完了し、TWRP が起動する（状態表示 `unlocked-twrp`）。あわせて root adb が使えるようになり、Amazon のアップデートサーバーへの接続がブロックされる。
- 実績: 所要約2分半。途中の fastbrick 書き込みが1回失敗して自動リトライされることがあるが、これは実績のある通常の挙動で、異常ではない。
- 失敗分岐: macOS で fastboot の通常転送がサイズ超過で拒否される場合は、`fastboot -S 1G` で分割サイズを指定して送る方法が知られている（実績環境の Apple Silicon Mac + platform-tools 37.0.3 では指定なしで実施できた）。30 分程度試行しても TWRP が出ない場合は停止条件 9 に従う。

注意: アンロック後に Fire OS を起動すると、純正リカバリの書き戻しで TWRP が消える。以後のモード遷移は Volume Down = hacked fastboot、Volume Up = recovery（実機確認済み）。

## STEP 2: バックアップを2種類取る

役割が違うので両方取る。**どちらか欠けたまま先へ進まない。**

### 2a. 復旧用バックアップ（firebreak）

```sh
firebreak backup
```

- 保存先: `<WORKDIR>/backups/<SERIAL>/`（`backup.json` 付き）。
- 成功条件: 全17項目（GPT、boot0/boot1、kb、dkb、lk、tee1/tee2、logo、expdb、MISC、boot、recovery、system、cache、userdata、GPT バックアップ）が記録される。実績: 合計 617MiB、約6分。
- RPMB 領域だけは TWRP から読めないため含まれない（ツールの仕様）。

### 2b. TECHO5 用バックアップ（backup-spot.py）

TECHO5 インストーラは生のイメージ形式（`expdb.img`、`lk.img`、`recovery.img`、`system.img` など）を要求するため、techo5-spot リポジトリの公式スクリプトでもう一式取る。実行タイミングは STEP 3 の LineageOS 導入後、TWRP から実行する（実績の順序）。

```sh
# techo5-spot リポジトリのルートで
python3 tools/backup-spot.py --serial <SERIAL> --include-system
```

- 保存先: `techo5-spot/backups/<SERIAL>/`。
- 成功条件: 全パーティションの md5 照合が OK（実績: system 1.74GB、cache 含む）。
- 失敗分岐: 途中で TWRP に「Unmodified System Partition」画面が出たら、【人間】に「Keep Read Only」をタップしてもらう。md5 不一致のコピーは確定しないので再実行する（既存バックアップは上書きされず、変化分はタイムスタンプ付きで別保存される）。`expdb.img` / `lk.img` / `recovery.img` / `system.img` が揃わなければ停止条件 5 に従い先へ進まない。
- あわせて LineageOS の boot パーティションのイメージを `backups/<SERIAL>/boot-lineage-18.1.img` として取得し、md5 照合が一致することを確認して techo5-spot 側のバックアップフォルダへ配置する（STEP 4 の `--build-only` の前提ファイル）。

## STEP 3: LineageOS 18.1 を入れる

TECHO5 インストーラは LineageOS が動いている状態を前提にするため、一度 Android に載せ替える。

1. ZIP の照合（停止条件 4）:

```sh
shasum -a 256 lineage-18.1-20251108-UNOFFICIAL-rook.zip
# 添付 .sha256sum の値と一致すること。実測: 2755428c124df88ffd3bc6a9c36db16bbe3b7e639883fd1092dc839ac5ae9d13
```

2. 【人間と協働】TWRP から ZIP をインストールし、data / cache / dalvik をワイプして再起動する。
   - 実績: ZIP 転送は 474,757,106 バイト、TWRP のスクリプトが正常終了（exit 0）。
3. 起動したら【人間】が画面で次を行う: ビルド番号を7回タップして開発者モードを有効化 → USB デバッグ ON → Rooted debugging ON → 自宅 Wi-Fi（2.4GHz 帯）に接続。
   - 既知の問題: 円形画面のキーボードでは数字が打てない。Wi-Fi パスワードに数字が含まれる場合は PC から追加した実績がある: `adb shell cmd wifi connect-network <SSID> wpa2 <パスフレーズ>`（パスフレーズの実値はログに残さない）。
4. タイムゾーンを Asia/Tokyo に直す（初期状態は UTC で表示がずれる）。

成功条件:

```sh
adb devices   # 端末が見える
adb root      # uid=0 で通る
```

失敗分岐: 再起動後にロック画面の時計が表示されれば LineageOS は起動している（実績では表示時刻が UTC のままだった）。`adb` で見えない場合は USB デバッグ未有効化を疑い、手順 3 を確認する。

注意: この LineageOS のカーネル（4.9.337）と Wi-Fi モジュールの vermagic 一致をインストーラが書き込み前に検査する。**別の LineageOS ビルドに差し替えない。**

## STEP 4: TECHO5 を入れる（techo5-spot インストーラ）

techo5-spot リポジトリのルートで実行する。

1. まず `--build-only` で事前ビルドだけを行う（この段階では実機に何も書かない）。

```sh
python3 tools/install-spot.py --serial <SERIAL> --name <SPOT_NAME> --build-only
```

- 成功条件: 署名済みマニフェストの照合が OK で、ブートイメージが構築される（実績: リリース v1.4.84、ブートイメージ 13,068,288 バイト）。
- 失敗分岐: カーネル／モジュールの vermagic 不一致で止まる → STEP 3 の LineageOS が v0.3 か再確認する。ここで止まる分には実機は無事。

2. 問題なければ本実行する。

```sh
python3 tools/install-spot.py --serial <SERIAL> --name <SPOT_NAME> --amazon-logo --ssh-key <SSH_KEY_PUB> --force
```

- `--amazon-logo` は起動時の Amazon ロゴを残す指定。`--ssh-key` は SSH 公開鍵の登録。
- 処理内容: 署名付きマニフェストで検証したリリースの取得 → LineageOS boot イメージからブートイメージ構築 → provision（名前、Home Assistant キー、SSH 公開鍵、rootfs の md5 照合つき転送）→ boot 書き込み → **system パーティション（mmcblk0p11）を消去してスロットストア化** → スロット a へ導入 → 初回起動の確認。
- 成功条件: スロット a が committed (good) になり、初回セットアップ画面（「Hello. This is … Tap to begin.」）が表示される。実績: 約3分半。
- Home Assistant キーは `backups/<SERIAL>/home-assistant.key` に保存される。**キーの値は転記しない。**
- 失敗分岐: 既存スロットストアがある個体では、vendor ツリー喪失防止のためインストーラが停止する → 停止条件 8 に従い、そのまま中止して状況を確認する。書き込み中に止まったように見えても**ケーブルと電源には絶対に触らない**。数分待ち、シリアルコンソールの出力を確認する。

3. 【人間】初回セットアップを画面で進める。実績の選択:

- 言語と時計: English、24時間表示
- タイムゾーン: Asia/Tokyo
- 名前: `<SPOT_NAME>`（英字）
- Home Assistant: 連携しない場合は「On its own」（単体運用）
- 自動更新: OFF（手動更新は可能）
- セットアップ完了後、本体の Settings → Privacy で SSH を ON にする

4. SSH ログイン確認（鍵を明示しないとデフォルトの鍵提示で失敗する）:

```sh
ssh -i <SSH_KEY_PRIV> -o IdentitiesOnly=yes root@<DEVICE_IP> 'slotctl status'
```

- 成功条件: スロット a が good と表示される。

## STEP 5: Muse 入り rootfs をビルドして載せる

素の TECHO5 には Muse と話す機能が無いので、本リポジトリ（techo5-muse）の rootfs をビルドする。実体は `tools/linux/deploy-rootfs.sh` で、環境変数で Spot 用の指定をする。

### ビルド要件

| 要件 | 内容 | 根拠 |
|---|---|---|
| Go | `echod/go.mod` が `go 1.27.0` を要求する。それ以降の toolchain を使う（実際に使った toolchain の版そのものは記録に無く**未確認**） | `echod/go.mod` |
| zig | 0.14.1（`techo5-shairport-sync-arm` / `techo5-nqptp-arm` を `tools/linux/build-shairport-sync.sh` でビルドするために必要。autotools も要る） | 移植作業ログ（2026-12-26） |
| Android NDK | r28（`bin/pryon_stream-arm` を `tools/vendorwake/build.sh` でビルドするために必要。`NDK` 環境変数で場所を指定） | 移植作業ログ（2026-12-26） |
| 入力ファイル一式 | techo5-spot の `inputs/`（Alpine minirootfs、apks312、ウェイクワードモデル）。`TECHO5_INPUTS` で指定する | `tools/linux/deploy-rootfs.sh` |
| デバイスオーバーレイ | techo5-spot の `tools/linux/rootfs`。`DEVICE_OVERLAY` で指定する | `docs/building.md` 系の手順・恒常化調査 |
| ビルドホスト | `--out` で tarball を手元に作るには、Linux x86_64 で qemu-user-static と binfmt-support が入り、`~/apk/apk.static` があること。macOS ではホスト側ビルドはできず、端末上ビルド（SSH 経由）になる | `tools/linux/deploy-rootfs.sh` 冒頭コメント |

`deploy-rootfs.sh` は次
...[truncated 8206 chars]
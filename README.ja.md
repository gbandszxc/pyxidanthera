<div align="center">

<img src="resources/icon.png" width="128" alt="Pyxidanthera アイコン" />

# Pyxidanthera (Pyxi)

[![Version](https://img.shields.io/github/v/release/gbandszxc/pyxidanthera?label=version)](../../releases)
[![License: MITNC-1.0](https://img.shields.io/badge/license-MITNC--1.0-red)](LICENSE)
![Platform](https://img.shields.io/badge/platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey)
![MyGo](https://img.shields.io/badge/MyGo-1.0-EE7C3C)
![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)
![Vue](https://img.shields.io/badge/Vue-3-42B883?logo=vuedotjs&logoColor=white)

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/pyxidanthera)

[简体中文](README.md) | [English](README.en.md) | **日本語**

</div>

---

Pyxidanthera は PC 向けのクロスプラットフォームなサードパーティ Pixiv クライアントです。イラスト・漫画・小説の閲覧と一括ダウンロードに加え、こだわりを持って設計した小説・漫画リーダーや、AI による小説まるごと翻訳といった機能を備えています。

![おすすめのイラスト・漫画・小説が並ぶ Pyxidanthera の発見ページ](docs/screenshots/discover.jpg)

## 開発の経緯

きっかけは、私が設計した小説翻訳ワークフロー用の skill を検証するために書いた、pixiv 小説の一括取得スクリプトでした。ターミナル操作が面倒なので AI に GUI に包ませ、でも閲覧とダウンロードが分断されたままで不満だったため、初期バージョンは pixiv の Web 版を webview で丸ごと埋め込んでいました。しかし見た目の違和感とリソース消費がどうにも納得できず、連休を使って普段使うページを独自 UI として一から作り直し、漫画と小説のリーダーも再設計しました。

せっかくここまでやったのだからと、バックエンドに Agent も組み込みました。これで翻訳と読書のワンストップ体験が完成し、最初に狙ったユースケースが一周回って閉じました……。

## ✨ 機能一覧

### 🌐 閲覧モード

pixiv の読み取り専用コンテンツを独自 UI で表示し、日々のブラウジングをまるごとカバーします。

- **ホームフィード**：おすすめと探索ギャラリーを混在表示。無限スクロール対応、イラスト／漫画／小説で絞り込み可能
- **チャンネルページ**：イラスト／漫画／小説の新作・おすすめ・ランキング・人気タグ。上部に R-18 クイックフィルター付き
- **フォローフィード**：フォロー中のユーザーの新着作品（イラスト／小説 × 全年齢／R-18）
- **検索**：キーワード検索と多軸ソート。数字だけの ID や Pixiv の URL から該当する作品・ユーザー・シリーズへ直接ジャンプ。Google 風の検索履歴サジェスト対応
- **ランキング／ブックマーク／閲覧履歴**：期間別ランキング。公開・非公開ブックマーク（タグ絞り込み対応）。ローカル閲覧履歴（ワンクリック消去、WebDAV 同期対応）
- **作品ビューア**：複数ページの逐次読み込み、全画面ページ送り＋フィルムストリップ式サムネイル、関連作品・コメントパネル、R-18 マスク
- **小説リーダー**：章送り・ページ送り・ルビ（ふりがな）対応、シリーズナビゲーション、関連作品とコメント表示
- **ソーシャル操作**：ブックマークの追加・解除、フォロー／解除、コメント・返信の投稿（テキスト・公式絵文字・スタンプ）
- **類似画像検索**：SauceNAO 連携。画像や URL をドラッグ＆ペーストするだけで出典作品を特定。検索履歴も保存されます

### 📥 ダウンロード

| 取得元 | 生成物 |
|---|---|
| 小説 1 本 / ユーザーの全小説 | TXT / Markdown / EPUB（EPUB は本文中の挿絵と表紙を埋め込み） |
| 小説シリーズ | まとめて取得：TXT / Markdown / EPUB として自動連結。Markdown と EPUB には目次付き |
| 単ページ・複数ページのイラスト、ユーザーの全イラスト・漫画 | 元画質のまま Pixiv の画像サーバーから直接ダウンロード |
| うごイラ | 元の解像度でループ再生する GIF |

### 📖 小説まるごと AI 翻訳

- **自分のモデルを使える**：OpenAI Chat Completions / Responses、Anthropic Messages の 3 プロトコルに対応。API キーは OS の資格情報ストアに保存されます
- **共有用語集**：翻訳前に作品全体で共有する固有名詞・別名・文体メモを整理できるので、章をまたいでも訳名がブレません
- **Agent カーネル駆動**：調整・翻訳・レビューのマルチロールが協調し、レビューは段階制——軽微な問題は配信をブロックせず、重大な問題はブロック単位でやり直します
- **完成された体験**：原文／訳文／対訳をいつでも切り替え可能。ストリーミングプレビューで思考の過程やトークン使用量を可視化。複数の小説をバックグラウンドで並列翻訳。確認待ちの状態は再起動後も復元。翻訳結果はファイルに書き出せます

### 🔐 アカウント・データ・アップデート

- **マルチアカウント**：ログインは独立した Chrome / Edge ウィンドウから Cookie を抽出する方式を優先し、未インストール時は内蔵ログインウィンドウへフォールバック。いつでも切り替え・ログアウト可能
- **資格情報の安全確保**：Cookie と API キーは OS の資格情報ストア（Windows Credential Manager / macOS Keychain / Linux Secret Service）にのみ保存。データベースにも入らず、UI やログに表示されることもありません
- **WebDAV 同期**：閲覧履歴・ログイン状態・SauceNAO キーを暗号化して自分のクラウドドライブへ同期。手動トリガー、エンドツーエンド暗号化
- **アプリ内アップデート**：署名付きの差分パッケージをダウンロードし、検証後に再起動で適用。手動での再インストールは不要です（deb / rpm インストールはシステムのパッケージマネージャーで更新）

## 📦 インストール

[Releases](../../releases) から各プラットフォームのインストーラーをダウンロードしてください。

| プラットフォーム | インストーラー |
|---|---|
| Windows x64 / arm64 | `.exe`（現在のユーザー向け、管理者権限不要） |
| macOS universal / Apple Silicon | `.dmg` |
| Linux x64 / arm64 | `.deb` / `.rpm` |

> 動作要件：Windows 10 / 11（WebView2 Runtime が必要。Windows 11 には同梱）；macOS 12 以降；Linux は GTK 4.14+ と WebKitGTK 6.0 が必要です（Ubuntu / Debian：`sudo apt install libwebkitgtk-6.0-4`）。Linux のログイン機能は実機での検証がまだです。

> **旧版からのアップグレード**：旧版を終了し、Release から Pyxidanthera をインストールしてください。初回起動時に旧データが見つかった場合は、設定・履歴・翻訳を一括でコピーできます。取り込みを確認してから旧版をアンインストールしてください。新版では再ログインし、API キーや同期の資格情報を再入力してください。

## 🔨 ソースからビルド

**前提条件**：Go 1.27 以上と [Bun](https://bun.sh)。MyGo は cgo を使わないため、C / C++ ツールチェーンは不要です。MyGo CLI は `go.mod` の `tool` ディレクティブで固定されており（`go tool mygo`）、グローバルインストールは不要です。

```bash
# Windows（PowerShell）
.\dev.ps1 install      # フロントエンド依存をインストール
.\dev.ps1 dev start    # 開発サービス起動：Vite + mygo dev + アプリウィンドウ

# macOS / Linux（Bash）
bash ./dev.sh install
bash ./dev.sh dev start
```

その他のよく使う操作：

```bash
.\dev.ps1 check        # フロントエンド型チェック/ビルド + mygo doctor/vet
.\dev.ps1 test         # Go の単体・統合テスト（完全オフライン）
.\dev.ps1 build        # リリース用インストーラーをパッケージ
.\dev.ps1 logs dev -f  # 開発ログを追跡
```

スクリプトのサブコマンド：`install` / `dev` / `frontend` / `build` / `check` / `test` / `test-live` / `test-ui` / `logs`。`go.mod` で固定された CLI を直接呼ぶこともできます：`go tool mygo dev`、`go tool mygo build`、`go tool mygo generate`、`go tool mygo doctor`、`go tool mygo vet`。スクリプトの詳細は `.\dev.ps1 -h` / `bash ./dev.sh -h` の出力を参照してください。パッケージング、更新署名、リリース手順は [docs/PACKAGING.md](docs/PACKAGING.md) にあります。

## 🏗️ アーキテクチャ

MyGo 1.0 の単一プロセス構成：Go 1.27 バックエンドと Vue 3 / TypeScript / @material/web フロントエンドがバインドサービスを介して直接つながり、フロントエンドの依存管理とビルドは Bun が担当します。**ローカル HTTP サーバー・固定ポート・常駐バックエンドプロセスは一切ありません**。pixiv の取得には `tls-client` でブラウザの TLS / HTTP2 フィンガープリントを再現し、データは SQLite に保存します。小説翻訳は自作の 3 プロトコル wire と Agent カーネル上で動作し、アプリ内アップデートは `mygo.Updater` が署名と差分を提供します。

アーキテクチャの詳細、データモデル、バインド契約は README では繰り返しません。真の情報源である [docs/SPEC.md](docs/SPEC.md) を直接ご覧ください。

## 🗂️ データと資格情報

| プラットフォーム | データ / 設定 |
|---|---|
| Windows インストール版 | `%LOCALAPPDATA%\pyxidanthera\{data,config}` |
| Windows ポータブル版（zip） | `<exe>/pyxidanthera/{data,config}` |
| macOS | `~/Library/Application Support/pyxidanthera/{data,config}` |
| Linux | `$XDG_DATA_HOME/pyxidanthera/data`、`$XDG_CONFIG_HOME/pyxidanthera/config` |
| 開発モード | リポジトリ直下の `data/`、`config/` |

ログイン状態、翻訳 API キー、WebDAV パスワード、同期パスフレーズは OS の資格情報ストアに保存されます。アプリ内アップデートやアンインストール後もデータディレクトリは残ります。

## 📚 ドキュメント

> ※ 以下のドキュメントはすべて中国語で書かれています。

| ドキュメント | 内容 |
|---|---|
| [docs/SPEC.md](docs/SPEC.md) | プロジェクト仕様の唯一の情報源：範囲 / アーキテクチャ / データモデル / IPC 契約 / リスク登録 |
| [GLOSSARY.md](GLOSSARY.md) | ドメイン用語集 |
| [DESIGN.md](DESIGN.md) | フロントエンドのビジュアル・インタラクション仕様（Material 3 トークン体系） |
| [docs/PIXIV-API.md](docs/PIXIV-API.md) | Pixiv エンドポイント契約の事実源 |
| [docs/PACKAGING.md](docs/PACKAGING.md) | パッケージング / 配布 / ビルド環境 / 更新署名 / リリース手順 |
| [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md) | サードパーティ依存とライセンス表記 |
| [docs/adr/](docs/adr/) | アーキテクチャ決定記録（ADR 0001 – 0060） |
| [docs/research/](docs/research/) | 外部 API 調査のエビデンスアーカイブ |
| [AGENTS.md](AGENTS.md) | AI コラボレーションの入口（agent が変更前に必読） |

## ⚠️ 免責事項

- 本ツールは、自分がアクセスする権利を持つコンテンツを個人的にローカルへ整理するためのものです。pixiv の利用規約とお住まいの地域の法令を遵守のうえご使用ください。一括クロール、再配布、商用目的での使用はできません。
- 本プロジェクトは pixiv（pixiv Inc.）と一切関係ありません。
- ローカルファースト・プライバシー重視の設計：エラーレポートやテレメトリは組み込んでいません。ログイン資格情報はお使いのマシンのシステム資格情報ストアにのみ保存されます。

## 📄 ライセンス

本プロジェクトのソースコードは [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE) のもとで公開されています。サードパーティ依存関係およびライセンス表記については [docs/THIRD-PARTY.md](docs/THIRD-PARTY.md) をご覧ください。

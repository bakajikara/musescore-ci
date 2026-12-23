# musescore-ci-warmup

[`bakajikara/MuseScore`](https://github.com/bakajikara/MuseScore)（フォーク）の `main` ブランチをクリーンに保ったまま、GitHub Actions の `ccache` と Qt キャッシュを定期ウォームアップするための管理リポジトリです。

## 何をするか

週 2 回（日本時間の月曜・木曜 03:00）および手動実行（`workflow_dispatch`）で以下を行います。

1. 全ブランチの古い `*-ccache-*` キャッシュ（ブランチ・種別ごとに最新 1 世代を保持）と、`main` と同一キーで他ブランチに重複している `install-qt-action-*` キャッシュを削除（`4.7` など別バージョンの Qt キャッシュは保持）
2. `bakajikara/MuseScore` の `main` で `build_windows.yml` が実行中または待機中であれば、進行中ビルドのキャンセルを防ぐためビルド起動をスキップ
3. `bakajikara/MuseScore` の `main` を上流（`musescore/MuseScore`）と同期（権限が無い／コンフリクト時は警告のみでスキップ）
4. `bakajikara/MuseScore` の `build_windows.yml` を `ref=main`, `platforms=windows_x64`, `build_mode=devel`, `publish=off` で起動（手動実行時に `trigger_build=false` にすれば掃除のみ実行可能）

このリポジトリ上で動くのは API 呼び出しのみ（月間数分程度）で、実際の Windows ビルドは公開リポジトリである `bakajikara/MuseScore` 側で実行されます。

## 初回セットアップ（必須）

### 1. Fine-grained Personal Access Token を作成

[Fine-grained personal access tokens 作成画面](https://github.com/settings/personal-access-tokens/new) を開き、以下の設定でトークンを発行します。

- **Token name**: 例 `musescore-ci-warmup`
- **Expiration**: 任意の有効期限（`No expiration` で無期限も選択可能）
- **Repository access**: **Only select repositories** → `bakajikara/MuseScore` のみ選択
- **Repository permissions**:
  - **Actions**: `Read and write`（必須: ワークフロー起動・実行状況確認・古いキャッシュ削除）
  - **Contents**: `Read and write`（任意: 上流からの `main` 自動同期を使う場合のみ。不要なら `No access` のままで動作します）

### 2. リポジトリ Secret に登録

[Actions secrets 設定画面](https://github.com/bakajikara/musescore-ci-warmup/settings/secrets/actions) で **New repository secret** をクリックして登録します。

- **Name**: `MUSESCORE_DISPATCH_TOKEN`
- **Secret**: 手順 1 で発行したトークン

### 3. 動作確認

[Actions タブ](https://github.com/bakajikara/musescore-ci-warmup/actions/workflows/warmup.yml) から **Run workflow** を手動実行し、`bakajikara/MuseScore` 側で `Build: Windows` が起動することを確認してください（`main` で `Build: Windows` が実行中の場合は安全のためスキップされます）。

## 運用メモ

- **トークン期限**: 有効期限を設定した場合は、期限前にトークンを再発行し、`MUSESCORE_DISPATCH_TOKEN` を更新してください。
- **60 日間アクティビティなしによる自動停止**: GitHub Actions の仕様で、リポジトリに 60 日間コミット等の更新がないと `schedule` が自動停止します（停止時は GitHub から通知メールが届き、Actions タブから 1 クリックで再有効化できます）。

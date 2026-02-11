# gitignored-sync

`gitignored-sync` 是一個以 Go 撰寫的 TUI 工具，用來**列出並同步（備份）Git repo 中「被 .gitignore 忽略（ignored）」的檔案**到指定目標資料夾。

這類檔案通常不適合進版控（可能包含本機開發用資料、機密設定、快取、sqlite、node_modules…），但你可能希望在多台開發機之間保留它們。

## 功能概念

- 來源（Source）：你正在開發的 Git 專案目錄
- 程式會用 Git 指令取得 ignored 檔案清單（等同 `git ls-files -o -i --exclude-standard`）
- 用 TUI 讓你勾選要備份的 ignored 檔案/群組
- 目標（Target）：你指定的備份根目錄；程式會建立 `Target\<專案資料夾名>\...` 的結構並複製檔案

> 目前偏向「單向同步」（把 ignored 檔案推到 Target）。未來若要加回寫/拉回，可再擴充成 subcommand。

## 需求

- Go（用來編譯/執行）
- Git（程式會呼叫 `git`）
- 來源目錄必須在 Git repo 內

## 安裝 / 編譯

在 repo 根目錄：

```powershell
# 編譯出執行檔（Windows 會是 gitignored-sync.exe）
go build .\cmd\gitignored-sync
go build -o .\dist\gitignored-sync.exe .\cmd\gitignored-sync

# 或安裝到 GOPATH/bin
go install .\cmd\gitignored-sync
```

## 使用方式

### 在專案目錄中執行（最常用）

```powershell
cd D:\YourRepo
E:\Path\To\gitignored-sync.exe -target X:\BackupRoot

# 預覽（不實際複製）
E:\Path\To\gitignored-sync.exe -target X:\BackupRoot -dry-run
```

### 指定來源目錄

```powershell
gitignored-sync.exe -source D:\YourRepo -target X:\BackupRoot
```

### 互動式來源輸入

若你**未指定 `-source`**，且以目前目錄作為來源時：
- 找不到 `.gitignore`（或目前目錄不是 git repo / 無法 `rev-parse`）
- 程式會提示你在命令列輸入 `source` 路徑再繼續

## TUI 操作

- ↑/↓：移動
- Space：切換勾選
- Ctrl+A：全選
- Ctrl+N：全不選
- Ctrl+Q：離開
- 直接輸入：篩選
- Backspace：刪除篩選字元
- ESC：清除篩選

## Legacy：sync-gitignored.ps1

根目錄的 `sync-gitignored.ps1` 是早期 PowerShell 版本（Go 版完成前的指令稿），仍可獨立使用；Go 版提供更好的互動式挑選體驗。

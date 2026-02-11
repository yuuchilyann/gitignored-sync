<#
.SYNOPSIS
將 Git repo 中被 .gitignore 忽略(ignored)的檔案，單向同步到指定目的地。

.DESCRIPTION
- 只會同步「被 Git 視為 ignored 的檔案」(等同 `git ls-files -o -i --exclude-standard`)。
- 單向同步：只複製/更新，不會刪除目的端多餘檔案。
- 目的端會建立一個與來源根目錄同名的資料夾，例如：Target\VideoSegmentSearch\...
- 支援 -DryRun 預覽將會複製/更新的檔案數量（不實際寫入）。
- 若未提供 Target，會提示使用者選擇/輸入備份目的地。

.PARAMETER Source
來源專案根目錄，例如：E:\VideoSegmentSearch
若未提供，預設為目前工作目錄($PWD)。

.PARAMETER Target
目的根目錄（必須由使用者指定），例如：X:\你的備份目錄
若未提供，會在列出 ignored 檔案後提示使用者設定。

.PARAMETER DryRun
只預覽不複製。

.PARAMETER PickTarget
使用資料夾選擇視窗讓使用者選擇目的根目錄。

.EXAMPLE
pwsh -NoProfile -ExecutionPolicy Bypass -File .\sync-gitignored.ps1

.EXAMPLE
pwsh -NoProfile -ExecutionPolicy Bypass -File .\sync-gitignored.ps1 -Target 'X:\你的備份目錄' -DryRun

.EXAMPLE
pwsh -NoProfile -ExecutionPolicy Bypass -File .\sync-gitignored.ps1 -PickTarget

.EXAMPLE
pwsh -NoProfile -ExecutionPolicy Bypass -File .\sync-gitignored.ps1 -Target 'X:\你的備份目錄'

.NOTES
如果你需要同步像 README.md/plan.md 這類通常會被 Git 追蹤(tracked)的檔案，這支腳本在預設規則下不會包含它們（除非它們在該 repo 中實際是 ignored）。
#>

[CmdletBinding()]
param(
    [Parameter(Mandatory = $false)]
    [string]$Source = (Get-Location).Path,

    [Parameter(Mandatory = $false)]
    [string]$Target,

    [switch]$PickTarget,

    [switch]$DryRun
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Resolve-FullPath {
    param([Parameter(Mandatory = $true)][string]$Path)
    return (Resolve-Path -LiteralPath $Path).Path
}

function Get-ProjectName {
    param([Parameter(Mandatory = $true)][string]$SourcePath)
    return (Split-Path -Leaf $SourcePath)
}

function New-DirectoryIfMissing {
    param([Parameter(Mandatory = $true)][string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Container)) {
        New-Item -ItemType Directory -Path $Path | Out-Null
    }
}

function Select-FolderViaDialog {
    param(
        [string]$Description = '請選擇目的根目錄 Target',
        [string]$InitialDirectory
    )

    $sync = [hashtable]::Synchronized(@{ Path = $null; Canceled = $true; Error = $null })

    $thread = [System.Threading.Thread]::new([System.Threading.ThreadStart]{
        try {
            Add-Type -AssemblyName System.Windows.Forms | Out-Null
            [System.Windows.Forms.Application]::EnableVisualStyles()

            $dlg = New-Object System.Windows.Forms.FolderBrowserDialog
            $dlg.Description = $Description
            $dlg.ShowNewFolderButton = $true
            if (-not [string]::IsNullOrWhiteSpace($InitialDirectory) -and (Test-Path -LiteralPath $InitialDirectory -PathType Container)) {
                $dlg.SelectedPath = $InitialDirectory
            }

            $result = $dlg.ShowDialog()
            if ($result -eq [System.Windows.Forms.DialogResult]::OK -and -not [string]::IsNullOrWhiteSpace($dlg.SelectedPath)) {
                $sync.Path = $dlg.SelectedPath
                $sync.Canceled = $false
            }
        } catch {
            $sync.Error = $_.Exception
        }
    })

    $thread.SetApartmentState([System.Threading.ApartmentState]::STA)
    $thread.Start()
    $thread.Join()

    if ($null -ne $sync.Error) {
        throw $sync.Error
    }

    if ($sync.Canceled) {
        return $null
    }

    return $sync.Path
}

function Start-ProcessCapture {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [Parameter(Mandatory = $true)][string[]]$ArgumentList,
        [switch]$BinaryStdOut
    )

    $psi = [System.Diagnostics.ProcessStartInfo]::new()
    $psi.FileName = $FilePath
    foreach ($arg in $ArgumentList) {
        [void]$psi.ArgumentList.Add($arg)
    }
    $psi.UseShellExecute = $false
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $psi.CreateNoWindow = $true

    $p = [System.Diagnostics.Process]::new()
    $p.StartInfo = $psi

    if (-not $p.Start()) {
        throw "Failed to start process: $FilePath"
    }

    $stdErrTask = $p.StandardError.ReadToEndAsync()

    if ($BinaryStdOut) {
        $ms = New-Object System.IO.MemoryStream
        $p.StandardOutput.BaseStream.CopyTo($ms)
        $p.WaitForExit()
        $stdErr = $stdErrTask.GetAwaiter().GetResult()
        if ($p.ExitCode -ne 0) {
            throw "Command failed (exit $($p.ExitCode)): $FilePath $($ArgumentList -join ' ')`n$stdErr"
        }
        return ,$ms.ToArray()
    } else {
        $stdOut = $p.StandardOutput.ReadToEnd()
        $p.WaitForExit()
        $stdErr = $stdErrTask.GetAwaiter().GetResult()
        if ($p.ExitCode -ne 0) {
            throw "Command failed (exit $($p.ExitCode)): $FilePath $($ArgumentList -join ' ')`n$stdErr"
        }
        return $stdOut
    }
}

function Get-GitTopLevel {
    param([Parameter(Mandatory = $true)][string]$AnyPathInRepo)

    $out = Start-ProcessCapture -FilePath 'git' -ArgumentList @('-C', $AnyPathInRepo, 'rev-parse', '--show-toplevel')
    return ($out.TrimEnd("`r", "`n"))
}

function Get-GitIgnoredFiles {
    param([Parameter(Mandatory = $true)][string]$RepoRoot)

    $bytes = Start-ProcessCapture -FilePath 'git' -ArgumentList @('-C', $RepoRoot, 'ls-files', '-o', '-i', '--exclude-standard', '-z') -BinaryStdOut

    $paths = New-Object System.Collections.Generic.List[string]
    $start = 0
    for ($i = 0; $i -lt $bytes.Length; $i++) {
        if ($bytes[$i] -eq 0) {
            $len = $i - $start
            if ($len -gt 0) {
                $s = [System.Text.Encoding]::UTF8.GetString($bytes, $start, $len)
                if (-not [string]::IsNullOrWhiteSpace($s)) {
                    $paths.Add($s)
                }
            }
            $start = $i + 1
        }
    }

    return $paths
}

function Normalize-GitPath {
    param([Parameter(Mandatory = $true)][string]$Path)
    return ($Path -replace '\\', '/')
}

function Copy-FileIfNeeded {
    param(
        [Parameter(Mandatory = $true)][string]$SourceFile,
        [Parameter(Mandatory = $true)][string]$DestFile,
        [switch]$DryRun
    )

    $destDir = Split-Path -Parent $DestFile
    if (-not $DryRun) {
        New-DirectoryIfMissing -Path $destDir
    }

    $shouldCopy = $true
    if (Test-Path -LiteralPath $DestFile -PathType Leaf) {
        $srcInfo = Get-Item -LiteralPath $SourceFile
        $dstInfo = Get-Item -LiteralPath $DestFile
        if (($srcInfo.Length -eq $dstInfo.Length) -and ($srcInfo.LastWriteTimeUtc -le $dstInfo.LastWriteTimeUtc)) {
            $shouldCopy = $false
        }
    }

    if (-not $shouldCopy) {
        return 'skipped'
    }

    if ($DryRun) {
        return 'would_copy'
    }

    $maxRetries = 3
    for ($attempt = 1; $attempt -le $maxRetries; $attempt++) {
        try {
            Copy-Item -LiteralPath $SourceFile -Destination $DestFile -Force
            return 'copied'
        } catch {
            if ($attempt -eq $maxRetries) {
                throw
            }
            Start-Sleep -Milliseconds (200 * $attempt)
        }
    }

    return 'failed'
}

function Format-Bytes {
    param([Parameter(Mandatory = $true)][long]$Bytes)
    $units = @('B', 'KB', 'MB', 'GB', 'TB')
    $value = [double]$Bytes
    $idx = 0
    while ($value -ge 1024 -and $idx -lt ($units.Count - 1)) {
        $value /= 1024
        $idx++
    }
    return ("{0:N2} {1}" -f $value, $units[$idx])
}

function Get-IgnoredFilesWithinSource {
    param(
        [Parameter(Mandatory = $true)][string]$SourceAbs,
        [Parameter(Mandatory = $true)][string]$RepoRootAbs,
        [Parameter(Mandatory = $true)][System.Collections.Generic.List[string]]$IgnoredGitRelPaths
    )

    $sourceRelFromRepo = [System.IO.Path]::GetRelativePath($RepoRootAbs, $SourceAbs)
    $sourceRelFromRepoNorm = Normalize-GitPath -Path $sourceRelFromRepo
    if ($sourceRelFromRepoNorm -eq '.') { $sourceRelFromRepoNorm = '' }

    $items = New-Object System.Collections.Generic.List[object]

    foreach ($gitRel in $IgnoredGitRelPaths) {
        $gitRelNorm = Normalize-GitPath -Path $gitRel

        $relToSource = $null
        if ([string]::IsNullOrEmpty($sourceRelFromRepoNorm)) {
            $relToSource = $gitRelNorm
        } else {
            if ($gitRelNorm -eq $sourceRelFromRepoNorm) {
                continue
            }
            $prefix = $sourceRelFromRepoNorm.TrimEnd('/') + '/'
            if (-not $gitRelNorm.StartsWith($prefix, [System.StringComparison]::OrdinalIgnoreCase)) {
                continue
            }
            $relToSource = $gitRelNorm.Substring($prefix.Length)
        }

        if ([string]::IsNullOrWhiteSpace($relToSource)) {
            continue
        }

        $srcFile = Join-Path $SourceAbs ($relToSource -replace '/', [System.IO.Path]::DirectorySeparatorChar)
        if (-not (Test-Path -LiteralPath $srcFile -PathType Leaf)) {
            continue
        }

        if (-not (Test-Path -LiteralPath $srcFile -PathType Leaf)) {
            continue
        }

        try {
            $info = Get-Item -LiteralPath $srcFile
        } catch {
            continue
        }

        $items.Add([PSCustomObject]@{
                RelPath = $relToSource
                SourcePath = $srcFile
                SizeBytes = [long]$info.Length
                LastWriteTimeUtc = $info.LastWriteTimeUtc
            })
    }

    return $items
}

function Get-GroupKeyFromRelPath {
    param(
        [Parameter(Mandatory = $true)][string]$RelPath
    )

    $bulkyNames = @('node_modules', '.vs', 'bin', 'obj', 'dist', 'build', '.next', '.nuxt', '.cache', 'coverage')
    $parts = (Normalize-GitPath -Path $RelPath).Split('/')
    for ($i = 0; $i -lt $parts.Length; $i++) {
        if ($bulkyNames -contains $parts[$i]) {
            return ($parts[0..$i] -join '/')
        }
    }

    return $null
}

function Build-SelectionEntries {
    param(
        [Parameter(Mandatory = $true)][System.Collections.Generic.List[object]]$IgnoredItems
    )

    $minGroupCount = 20
    $groupCandidates = @{}
    foreach ($it in $IgnoredItems) {
        $key = Get-GroupKeyFromRelPath -RelPath $it.RelPath
        if ([string]::IsNullOrWhiteSpace($key)) {
            continue
        }
        if (-not $groupCandidates.ContainsKey($key)) {
            $groupCandidates[$key] = New-Object System.Collections.Generic.List[object]
        }
        $groupCandidates[$key].Add($it)
    }

    $groupEntries = New-Object System.Collections.Generic.List[object]
    $ungrouped = New-Object System.Collections.Generic.List[object]

    foreach ($it in $IgnoredItems) {
        $key = Get-GroupKeyFromRelPath -RelPath $it.RelPath
        if ([string]::IsNullOrWhiteSpace($key)) {
            $ungrouped.Add($it)
            continue
        }

        $count = $groupCandidates[$key].Count
        if ($count -ge $minGroupCount) {
            continue
        }

        $ungrouped.Add($it)
    }

    foreach ($key in $groupCandidates.Keys) {
        $count = $groupCandidates[$key].Count
        if ($count -lt $minGroupCount) {
            continue
        }
        $size = ($groupCandidates[$key] | Measure-Object -Property SizeBytes -Sum).Sum
        $isBulky = $key -match '(?i)(^|/)(node_modules|\.vs|bin|obj|dist|build|\.next|\.nuxt|\.cache|coverage)$'
        $groupEntries.Add([PSCustomObject]@{
                Kind = 'group'
                Key = $key
                Display = ("{0}/* ({1} files, {2})" -f $key, $count, (Format-Bytes -Bytes $size))
                Count = $count
                SizeBytes = [long]$size
                Selected = (-not $isBulky)
            })
    }

    $fileEntries = New-Object System.Collections.Generic.List[object]
    foreach ($it in $ungrouped) {
        $fileEntries.Add([PSCustomObject]@{
                Kind = 'file'
                Key = $it.RelPath
                Display = $it.RelPath
                Count = 1
                SizeBytes = [long]$it.SizeBytes
                Selected = $true
                Item = $it
            })
    }

    $all = New-Object System.Collections.Generic.List[object]
    foreach ($g in ($groupEntries | Sort-Object -Property Key)) { $all.Add($g) }
    foreach ($f in ($fileEntries | Sort-Object -Property Key)) { $all.Add($f) }

    return [PSCustomObject]@{
        GroupEntries = $groupEntries
        FileEntries = $fileEntries
        AllEntries = $all
        GroupMap = $groupCandidates
    }
}

function Show-SelectionEntries {
    param(
        [Parameter(Mandatory = $true)][System.Collections.Generic.List[object]]$Entries
    )

    for ($i = 0; $i -lt $Entries.Count; $i++) {
        $e = $Entries[$i]
        $mark = if ($e.Selected) { '[*]' } else { '[ ]' }
        Write-Host ("{0,3}. {1} {2}" -f ($i + 1), $mark, $e.Display)
    }
}

function Prompt-SelectEntries {
    param(
        [Parameter(Mandatory = $true)][System.Collections.Generic.List[object]]$Entries
    )

    Write-Host ''
    Write-Host '可選擇要備份的項目：'
    Write-Host '  - 輸入編號(可用逗號/空白分隔)切換勾選'
    Write-Host '  - A 全選, N 全不選, D 完成'

    while ($true) {
        Show-SelectionEntries -Entries $Entries
        $input = Read-Host '請輸入指令'

        if ([string]::IsNullOrWhiteSpace($input)) {
            continue
        }

        if ($input -match '^[Dd]$') {
            break
        }
        if ($input -match '^[Aa]$') {
            foreach ($e in $Entries) { $e.Selected = $true }
            continue
        }
        if ($input -match '^[Nn]$') {
            foreach ($e in $Entries) { $e.Selected = $false }
            continue
        }

        $parts = $input -split '[,\s]+'
        foreach ($p in $parts) {
            if ([string]::IsNullOrWhiteSpace($p)) { continue }
            if ($p -notmatch '^\d+$') { continue }
            $idx = [int]$p - 1
            if ($idx -ge 0 -and $idx -lt $Entries.Count) {
                $Entries[$idx].Selected = -not $Entries[$idx].Selected
            }
        }
    }

    return $Entries
}

function Prompt-ForTarget {
    param(
        [switch]$PickTarget
    )

    if ($PickTarget) {
        $picked = Select-FolderViaDialog -Description '請選擇備份目的根目錄 Target'
        if ([string]::IsNullOrWhiteSpace($picked)) {
            return $null
        }
        return $picked
    }

    Write-Host ''
    Write-Host '請設定備份目的根目錄 Target：'
    Write-Host '  1) 跳出資料夾選擇視窗'
    Write-Host '  2) 手動輸入路徑'
    Write-Host '  3) 取消'
    $choice = Read-Host '請輸入 1/2/3'

    switch ($choice) {
        '1' {
            $picked = Select-FolderViaDialog -Description '請選擇備份目的根目錄 Target'
            if ([string]::IsNullOrWhiteSpace($picked)) {
                return $null
            }
            return $picked
        }
        '2' {
            $path = Read-Host '請輸入 Target（例：X:\\你的備份目錄）。留空取消'
            if ([string]::IsNullOrWhiteSpace($path)) {
                return $null
            }
            return $path
        }
        default {
            return $null
        }
    }
}

# --- Main ---

if (-not (Get-Command git -ErrorAction SilentlyContinue)) {
    throw "找不到 git。請先安裝 Git for Windows，並確保 git 在 PATH 中。"
}

$sourceAbs = Resolve-FullPath -Path $Source

if (-not (Test-Path -LiteralPath $sourceAbs -PathType Container)) {
    throw "Source 不存在或不是資料夾：$sourceAbs"
}

$repoRoot = Get-GitTopLevel -AnyPathInRepo $sourceAbs
$repoRootAbs = Resolve-FullPath -Path $repoRoot
$ignored = Get-GitIgnoredFiles -RepoRoot $repoRootAbs

Write-Host "Source: $sourceAbs"
Write-Host "RepoRoot: $repoRootAbs"

# Step 1: 找出 .gitignore
Write-Host ''
Write-Host 'Step 1/4: 尋找 .gitignore 檔案'
$gitignoreFiles = @()
try {
    $gitignoreFiles = Get-ChildItem -LiteralPath $repoRootAbs -Filter '.gitignore' -Recurse -Force -File -ErrorAction SilentlyContinue |
    Where-Object { $_.FullName.StartsWith($sourceAbs, [System.StringComparison]::OrdinalIgnoreCase) -or $sourceAbs.StartsWith($_.DirectoryName, [System.StringComparison]::OrdinalIgnoreCase) } |
    Select-Object -ExpandProperty FullName
} catch {
    $gitignoreFiles = @()
}
if ($gitignoreFiles.Count -eq 0) {
    Write-Host '（找不到 .gitignore 檔案；仍會依 Git exclude-standard 規則列出 ignored）'
} else {
    $gitignoreFiles | ForEach-Object { Write-Host "- $_" }
}

# Step 2: 列出 ignored
Write-Host ''
Write-Host 'Step 2/4: 列出 ignored 檔案（相對於目前目錄）'
$ignoredItems = Get-IgnoredFilesWithinSource -SourceAbs $sourceAbs -RepoRootAbs $repoRootAbs -IgnoredGitRelPaths $ignored

if ($ignoredItems.Count -eq 0) {
    Write-Host '沒有找到 ignored 檔案。'
    exit 0
}

$selectionPlan = Build-SelectionEntries -IgnoredItems $ignoredItems
$totalBytes = ($ignoredItems | Measure-Object -Property SizeBytes -Sum).Sum
Write-Host ("共 {0} 個檔案，合計 {1}" -f $ignoredItems.Count, (Format-Bytes -Bytes $totalBytes))
Write-Host ''
Write-Host '已將大量項目以群組顯示（例如 node_modules/*），避免逐筆列出。'

Prompt-SelectEntries -Entries $selectionPlan.AllEntries | Out-Null

$selectedItems = New-Object System.Collections.Generic.List[object]
foreach ($entry in $selectionPlan.AllEntries) {
    if (-not $entry.Selected) { continue }
    if ($entry.Kind -eq 'group') {
        foreach ($it in $selectionPlan.GroupMap[$entry.Key]) {
            $selectedItems.Add($it)
        }
    } else {
        $selectedItems.Add($entry.Item)
    }
}

if ($selectedItems.Count -eq 0) {
    Write-Host '未選擇任何項目，已取消。'
    exit 0
}

# Step 3: 讓使用者指定目的地
Write-Host ''
Write-Host 'Step 3/4: 設定備份目的地'
if ([string]::IsNullOrWhiteSpace($Target)) {
    $Target = Prompt-ForTarget -PickTarget:$PickTarget
    if ([string]::IsNullOrWhiteSpace($Target)) {
        throw '未指定 Target，已取消。'
    }
}

if (-not (Test-Path -LiteralPath $Target -PathType Container)) {
    if ($DryRun) {
        throw "Target 不存在（DryRun 不會建立資料夾）：$Target"
    }
    New-Item -ItemType Directory -Path $Target | Out-Null
}
$targetAbs = Resolve-FullPath -Path $Target

$projectName = Get-ProjectName -SourcePath $sourceAbs
$targetProjectRoot = Join-Path $targetAbs $projectName

# Step 4: 確認並開始備份
Write-Host ''
Write-Host 'Step 4/4: 確認並開始備份'
Write-Host "Target: $targetAbs"
Write-Host "TargetProjectRoot: $targetProjectRoot"
Write-Host ("即將備份 {0} 個檔案（{1}）" -f $ignoredItems.Count, (Format-Bytes -Bytes $totalBytes))

$confirm = Read-Host '是否開始備份？輸入 Y 確認，其它鍵取消'
if ($confirm -notin @('Y', 'y')) {
    Write-Host '已取消。'
    exit 0
}

if (-not $DryRun) {
    New-DirectoryIfMissing -Path $targetProjectRoot
}

$copied = 0
$skipped = 0
$wouldCopy = 0
$failed = 0
$failList = New-Object System.Collections.Generic.List[string]

$selectedBytes = ($selectedItems | Measure-Object -Property SizeBytes -Sum).Sum
Write-Host ("實際備份 {0} 個檔案（{1}）" -f $selectedItems.Count, (Format-Bytes -Bytes $selectedBytes))

$count = $selectedItems.Count
for ($i = 0; $i -lt $count; $i++) {
    $it = $selectedItems[$i]
    $relToSource = $it.RelPath
    $srcFile = $it.SourcePath
    $dstFile = Join-Path $targetProjectRoot ($relToSource -replace '/', [System.IO.Path]::DirectorySeparatorChar)

    $percent = [int](($i * 100) / [Math]::Max(1, $count))
    Write-Progress -Activity '備份 ignored 檔案' -Status ("{0}/{1} {2}" -f ($i + 1), $count, $relToSource) -PercentComplete $percent

    try {
        $result = Copy-FileIfNeeded -SourceFile $srcFile -DestFile $dstFile -DryRun:$DryRun
        switch ($result) {
            'copied' { $copied++ }
            'skipped' { $skipped++ }
            'would_copy' { $wouldCopy++ }
        }
    } catch {
        $failed++
        $failList.Add("$relToSource -> $($_.Exception.Message)")
    }
}
Write-Progress -Activity '備份 ignored 檔案' -Completed

Write-Host ''
if ($DryRun) {
    Write-Host "結果（DryRun）：would_copy=$wouldCopy, skipped=$skipped, failed=$failed"
} else {
    Write-Host "結果：copied=$copied, skipped=$skipped, failed=$failed"
}

if ($failed -gt 0) {
    Write-Host '失敗清單：' -ForegroundColor Yellow
    $failList | ForEach-Object { Write-Host "- $_" -ForegroundColor Yellow }
    exit 2
}

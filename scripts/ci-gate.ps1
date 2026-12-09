param(
    [Parameter(Mandatory = $true)][ValidateSet('classify-pr', 'pr-gate', 'release-gate')][string]$Action,
    [string]$FilesJson,
    [string]$Repository,
    [int]$PullNumber,
    [string]$ExpectedHeadSha,
    [string]$ExpectedBaseSha,
    [int]$ChangedFilesCount,
    [string]$RepositoryPath,
    [string]$ChangesResult,
    [string]$Mode,
    [string]$ReleaseSelectionResult,
    [string]$VerifyResult,
    [string]$ReleaseProfile,
    [string]$GoTestResult,
    [string]$PackageVerifyResult,
    [string]$BrowserE2EResult
)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

$protectedDocs = @('README.md', '验证记录.md')
$rootDocs = $protectedDocs + @('游戏简介.md', '热更新设计.md', '稀有异象设计.md', '鱼来世界开发规格.md', 'SPEC-sea-frame-rate.md', 'tasks/plan.md', 'tasks/todo.md')

function Test-DocPath([string]$path) {
    if ($path -cmatch '(?:\A|/)\.{1,2}(?:/|\z)') { return $false }
    return $path -cin $rootDocs -or $path -cmatch '\Aspec/(?:[^/\\]+/)*[^/\\]+\.md\z'
}

function Convert-FileList([string]$json) {
    if (-not $json.TrimStart().StartsWith('[')) { throw 'Expected a JSON file array' }
    # Wrapping preserves the array shape on both Windows PowerShell and pwsh.
    $parsed = ConvertFrom-Json -InputObject ('{"files":' + $json + '}')
    foreach ($file in $parsed.files) {
        if ($file -isnot [PSCustomObject] -or $file.filename -isnot [string] -or $file.status -isnot [string] -or ($null -ne $file.previous_filename -and $file.previous_filename -isnot [string])) { throw 'Invalid PR file entry' }
        $file
    }
}

function Invoke-PrApi([string]$endpoint) {
    $response = gh api $endpoint
    if ($LASTEXITCODE -ne 0) { throw "PR API failed: $endpoint" }
    return ($response -join "`n")
}

function Assert-PrSnapshot([string]$endpoint) {
    $pr = ConvertFrom-Json -InputObject (Invoke-PrApi $endpoint)
    if ($pr.head.sha -cne $ExpectedHeadSha -or $pr.base.sha -cne $ExpectedBaseSha -or $pr.changed_files -ne $ChangedFilesCount) { throw 'PR snapshot does not match event' }
}

switch ($Action) {
    'classify-pr' {
        try {
            if ($PSBoundParameters.ContainsKey('ChangedFilesCount') -and ($ChangedFilesCount -le 0 -or $ChangedFilesCount -gt 3000)) { return 'mode=code' }
            if ($PSBoundParameters.ContainsKey('FilesJson')) {
                $files = @(Convert-FileList $FilesJson)
                if (-not $PSBoundParameters.ContainsKey('ChangedFilesCount')) { $ChangedFilesCount = $files.Count }
            } else {
                if (-not $Repository -or $PullNumber -le 0 -or -not $ExpectedHeadSha -or -not $ExpectedBaseSha -or $ChangedFilesCount -le 0) { return 'mode=code' }
                $endpoint = "repos/$Repository/pulls/$PullNumber"
                Assert-PrSnapshot $endpoint
                $files = @()
                for ($page = 1; $page -le [Math]::Ceiling($ChangedFilesCount / 100); $page++) {
                    $files += @(Convert-FileList (Invoke-PrApi "$endpoint/files?per_page=100&page=$page"))
                }
                Assert-PrSnapshot $endpoint
            }
        } catch {
            # An API/JSON failure requires code verification, not a failed classification job.
            $global:LASTEXITCODE = 0
            return 'mode=code'
        }
        if ($ChangedFilesCount -le 0 -or $ChangedFilesCount -gt 3000 -or $files.Count -ne $ChangedFilesCount) { return 'mode=code' }
        $seen = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
        foreach ($file in $files) {
            if (-not $seen.Add($file.filename)) { return 'mode=code' }
            if ($file.status -cnotin @('added', 'modified', 'removed', 'renamed', 'copied', 'changed', 'unchanged') -or -not (Test-DocPath $file.filename)) { return 'mode=code' }
            if ($file.status -ceq 'removed' -and $file.filename -cin $protectedDocs) { return 'mode=code' }
            if ($file.status -ceq 'renamed' -and (-not $file.previous_filename -or $file.previous_filename -cin $protectedDocs)) { return 'mode=code' }
            if ($file.previous_filename -and -not (Test-DocPath $file.previous_filename)) { return 'mode=code' }
        }
        if ($PSBoundParameters.ContainsKey('RepositoryPath')) {
            if ([string]::IsNullOrWhiteSpace($RepositoryPath)) { throw 'Repository path must not be empty' }
            foreach ($doc in $protectedDocs) {
                $item = Get-Item -LiteralPath (Join-Path $RepositoryPath $doc) -ErrorAction SilentlyContinue
                if (-not $item -or $item.PSIsContainer -or $item.Length -le 0) { throw "Required release document missing or empty: $doc" }
            }
        }
        return 'mode=pure_docs'
    }
    'pr-gate' {
        if ($ChangesResult -cne 'success') { throw "PR changes failed: $ChangesResult" }
        switch -CaseSensitive ($Mode) {
            'pure_docs' { $allowed = @('skipped', 'success') }
            'code' { $allowed = @('success') }
            default { throw "Unknown PR mode: $Mode" }
        }
        if ($ReleaseSelectionResult -cnotin $allowed -or $VerifyResult -cnotin $allowed) { throw "PR gate failed ($Mode): release-selection=$ReleaseSelectionResult, verify=$VerifyResult" }
    }
    'release-gate' {
        $optional = @('skipped', 'success')
        switch -CaseSensitive ($ReleaseProfile) {
            'legacy-csharp' { $allowedGo = $optional; $allowedBrowser = $optional }
            'legacy-go' { $allowedGo = @('success'); $allowedBrowser = $optional }
            'native' { $allowedGo = @('success'); $allowedBrowser = @('success') }
            default { throw "Unknown release profile: $ReleaseProfile" }
        }
        if ($GoTestResult -cnotin $allowedGo -or $PackageVerifyResult -cne 'success' -or $BrowserE2EResult -cnotin $allowedBrowser) { throw "Release gate failed ($ReleaseProfile): go-test=$GoTestResult, package-verify=$PackageVerifyResult, browser-e2e=$BrowserE2EResult" }
    }
}

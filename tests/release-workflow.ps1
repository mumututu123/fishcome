$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false
$projectRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$outputRoot = Join-Path $projectRoot 'test-output'
$testRoot = Join-Path $outputRoot ('.release-' + [Guid]::NewGuid().ToString('N'))
$resolver = Join-Path $projectRoot 'scripts\resolve-release.ps1'
$gate = Join-Path $projectRoot 'scripts/ci-gate.ps1'
New-Item -ItemType Directory -Path $testRoot -Force | Out-Null
function Assert($condition, $message) { if (-not $condition) { throw $message } }
function Commit-Fixture($text) {
    Set-Content -LiteralPath (Join-Path $testRoot 'fixture.txt') -Value $text
    git add fixture.txt
    git -c user.name=release-test -c user.email=release-test@example.invalid commit --quiet -m $text
    if ($LASTEXITCODE -ne 0) { throw '测试仓库提交失败' }
    git rev-parse HEAD
}
Push-Location -LiteralPath $testRoot
try {
    git init --quiet
    New-Item -ItemType Directory -Path launcher | Out-Null
    Set-Content -LiteralPath launcher/Program.cs -Value '// C# launcher'
    git add launcher/Program.cs
    $first = Commit-Fixture 'first'
    git tag v0.1.0
    $second = Commit-Fixture 'second'
    git -c user.name=release-test -c user.email=release-test@example.invalid tag -a v0.2.0-beta.1 -m beta
    $envFile = Join-Path $testRoot 'github-env.txt'
    $new = & $resolver -Tag ' V1.0.0 ' -EventName workflow_dispatch -RepositoryPath $testRoot -EnvironmentFile $envFile
    Assert ($new.Tag -ceq 'V1.0.0' -and $new.Version -eq '1.0.0' -and $new.Commit -eq $second -and -not $new.TagExists) '无标签手动发布应使用所选提交，支持大写V和首尾空白'
    Assert ((Get-Content -LiteralPath $envFile -Raw).Contains("RELEASE_COMMIT=$second")) '发行提交必须写入后续步骤环境'
    git show-ref --verify --quiet refs/tags/V1.0.0
    Assert ($LASTEXITCODE -eq 1) '构建前不应提前创建新版本标签'
    $existing = & $resolver -Tag v0.1.0 -EventName workflow_dispatch -RepositoryPath $testRoot -EnvironmentFile ''
    Assert ($existing.Commit -eq $first -and $existing.TagExists) '重发已有标签必须构建该标签的提交'
    $annotated = & $resolver -Tag v0.2.0-beta.1 -EventName push -RepositoryPath $testRoot -EnvironmentFile ''
    Assert ($annotated.Commit -eq $second -and $annotated.TagExists) '注解标签推送必须解引用到正确提交'
    foreach ($case in @(@('v9.9.9', 'push'), @('../master', 'workflow_dispatch'), @('v1.0.0;bad', 'workflow_dispatch'))) {
        $rejected = $false
        try { & $resolver -Tag $case[0] -EventName $case[1] -RepositoryPath $testRoot -EnvironmentFile '' | Out-Null } catch { $rejected = $true }
        Assert $rejected '缺失的推送标签或非法版本必须拒绝'
    }
    Write-Output '发行版本解析通过：新标签手动发布、已有标签、注解标签、环境传递和非法输入。'

    Set-Content -LiteralPath go.mod -Value 'module fixture'
    git add go.mod
    $goFirst = Commit-Fixture 'legacy-go first'
    git tag v0.2.4
    $goLast = Commit-Fixture 'legacy-go last'
    git tag v0.2.9
    New-Item -ItemType Directory -Path internal/sim | Out-Null
    Set-Content -LiteralPath internal/sim/grid.go -Value 'package sim'
    git add internal/sim/grid.go
    $native = Commit-Fixture 'native'
    git tag v1.0.0
    foreach ($case in @(
        @{ Tag = 'v0.1.0'; Commit = $first; Profile = 'legacy-csharp'; Platforms = 'windows' },
        @{ Tag = 'v0.2.4'; Commit = $goFirst; Profile = 'legacy-go'; Platforms = 'windows,linux' },
        @{ Tag = 'v0.2.9'; Commit = $goLast; Profile = 'legacy-go'; Platforms = 'windows,linux' },
        @{ Tag = 'v1.0.0'; Commit = $native; Profile = 'native'; Platforms = 'windows,linux' }
    )) {
        $release = & $resolver -Tag $case.Tag -EventName push -RepositoryPath $testRoot -EnvironmentFile $envFile
        Assert ($release.Commit -eq $case.Commit -and $release.ReleaseProfile -ceq $case.Profile) "错误的发布类型：$($case.Tag)"
        Assert ($release.Legacy -is [bool] -and $release.Legacy -eq ($case.Profile -eq 'legacy-csharp')) "错误的 Legacy：$($case.Tag)"
        Assert ($release.Platforms -is [array] -and ($release.Platforms -join ',') -ceq $case.Platforms) "错误的 Platforms：$($case.Tag)"
        Assert ((Get-Content -LiteralPath $envFile)[-1] -ceq "RELEASE_PROFILE=$($case.Profile)") '发行类型必须写入后续步骤环境'
    }
    Assert (Test-Path -LiteralPath $gate -PathType Leaf) '缺少门禁辅助脚本'
    Set-Content -LiteralPath README.md -Value 'readme'
    Set-Content -LiteralPath 验证记录.md -Value 'verification'
    function Assert-Throws([scriptblock]$operation, [string]$message) {
        $rejected = $false
        try { & $operation | Out-Null } catch { $rejected = $true }
        Assert $rejected $message
    }
    foreach ($case in @(
        @{ File = 'README.md'; Mode = 'pure_docs' },
        @{ File = '验证记录.md'; Mode = 'pure_docs' },
        @{ File = '游戏简介.md'; Mode = 'pure_docs' },
        @{ File = '热更新设计.md'; Mode = 'pure_docs' },
        @{ File = '稀有异象设计.md'; Mode = 'pure_docs' },
        @{ File = '鱼来世界开发规格.md'; Mode = 'pure_docs' },
        @{ File = 'SPEC-sea-frame-rate.md'; Mode = 'pure_docs' },
        @{ File = 'spec/SPEC-ci-verify-split.md'; Mode = 'pure_docs' },
        @{ File = 'spec/nested/design.md'; Mode = 'pure_docs' },
        @{ File = 'tasks/plan.md'; Mode = 'pure_docs' },
        @{ File = 'tasks/todo.md'; Mode = 'pure_docs' },
        @{ File = 'tasks/plan-ci.md'; Mode = 'code' },
        @{ File = 'tasks/todo-ci.md'; Mode = 'code' },
        @{ File = 'tasks/test-coverage-map.md'; Mode = 'code' },
        @{ File = 'tasks/baseline-ci.json'; Mode = 'code' },
        @{ File = 'go.mod'; Mode = 'code' },
        @{ File = 'package-lock.json'; Mode = 'code' },
        @{ File = 'readme.md'; Mode = 'code' },
        @{ File = 'Spec/design.md'; Mode = 'code' },
        @{ File = 'spec\design.md'; Mode = 'code' },
        @{ File = 'spec/design.MD'; Mode = 'code' },
        @{ File = 'spec/config.json'; Mode = 'code' },
        @{ File = 'spec/../other.md'; Mode = 'code' },
        @{ File = 'tasks/nested/plan-ci.md'; Mode = 'code' },
        @{ File = 'other.md'; Mode = 'code' }
    )) {
        $json = ConvertTo-Json -InputObject @(@{ filename = $case.File; status = 'modified' }) -Compress
        $mode = & $gate -Action classify-pr -FilesJson $json -ChangedFilesCount 1 -RepositoryPath $testRoot
        Assert ($mode -ceq "mode=$($case.Mode)") "错误的文档分类：$($case.File)"
    }
    foreach ($case in @(
        @{ filename = 'README.md'; status = 'removed' },
        @{ filename = '验证记录.md'; status = 'removed' },
        @{ filename = 'spec/old.md'; status = 'renamed'; previous_filename = 'README.md' },
        @{ filename = 'spec/old.md'; status = 'renamed'; previous_filename = '验证记录.md' },
        @{ filename = 'spec/old.md'; status = 'renamed'; previous_filename = 'go.mod' }
    )) {
        $json = ConvertTo-Json -InputObject @($case) -Compress
        Assert ((& $gate -Action classify-pr -FilesJson $json -ChangedFilesCount 1 -RepositoryPath $testRoot) -ceq 'mode=code') '删除或重命名受保护/代码文件必须执行代码验证'
    }
    $readmeJson = '[{"filename":"README.md","status":"modified"}]'
    Assert ((& $gate -Action classify-pr -FilesJson $readmeJson) -ceq 'mode=pure_docs') '注入列表可以直接用于分类'
    Assert ((& $gate -Action classify-pr -FilesJson '[{"filename":"spec/old.md","status":"removed"}]') -ceq 'mode=pure_docs') '非受保护文档允许删除'
    Assert ((& $gate -Action classify-pr -FilesJson '[{"filename":"spec/new.md","status":"renamed","previous_filename":"spec/old.md"}]') -ceq 'mode=pure_docs') '白名单内非受保护文档允许重命名'
    foreach ($count in @(3001, 2, 0, -1)) {
        Assert ((& $gate -Action classify-pr -FilesJson $readmeJson -ChangedFilesCount $count) -ceq 'mode=code') "文件数量不可信：$count"
    }
    Assert ((& $gate -Action classify-pr -FilesJson '[]' -ChangedFilesCount 1) -ceq 'mode=code') '空文件列表必须执行代码验证'
    Assert ((& $gate -Action classify-pr -FilesJson 'invalid' -ChangedFilesCount 1) -ceq 'mode=code') '非法 JSON 必须执行代码验证'
    Assert ((& $gate -Action classify-pr -FilesJson '{"filename":"README.md","status":"modified"}' -ChangedFilesCount 1) -ceq 'mode=code') '非数组 JSON 必须执行代码验证'
    Assert ((& $gate -Action classify-pr -FilesJson '[[{"filename":"README.md","status":"modified"}]]' -ChangedFilesCount 1) -ceq 'mode=code') '嵌套文件数组必须执行代码验证'
    Assert ((& $gate -Action classify-pr -FilesJson '[{"filename":"README.md","status":"modified"},{"filename":"README.md","status":"modified"}]' -ChangedFilesCount 2) -ceq 'mode=code') '重复文件不能充当完整列表'
    Assert-Throws { & $gate -Action classify-pr -FilesJson $readmeJson -RepositoryPath '' } '显式传入空仓库路径必须失败'
    foreach ($file in @('README.md', '验证记录.md')) {
        Remove-Item -LiteralPath $file
        Assert-Throws { & $gate -Action classify-pr -FilesJson $readmeJson -ChangedFilesCount 1 -RepositoryPath $testRoot } "缺失 $file 必须失败"
        New-Item -ItemType File -Path $file | Out-Null
        Assert-Throws { & $gate -Action classify-pr -FilesJson $readmeJson -ChangedFilesCount 1 -RepositoryPath $testRoot } "空文件 $file 必须失败"
        Set-Content -LiteralPath $file -Value 'restored'
    }

    # Replace only the remote API boundary; exercise actual pagination and SHA checks.
    $apiHead = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
    $apiBase = 'cccccccccccccccccccccccccccccccccccccccc'
    $apiCount = 101
    $apiFail = $false
    $pageFail = $false
    $headChanges = $false
    $baseChanges = $false
    $secondPageCount = 1
    function gh {
        $global:LASTEXITCODE = 0
        if ($apiFail) { $global:LASTEXITCODE = 1; return }
        switch -Exact ($args[1]) {
            'repos/example/project/pulls/1' { return (ConvertTo-Json -InputObject @{ head = @{ sha = $apiHead }; base = @{ sha = $apiBase }; changed_files = $apiCount } -Compress) }
            'repos/example/project/pulls/1/files?per_page=100&page=1' {
                return (ConvertTo-Json -InputObject @(1..100 | ForEach-Object { @{ filename = "spec/$_.md"; status = 'modified' } }) -Compress)
            }
            'repos/example/project/pulls/1/files?per_page=100&page=2' {
                if ($pageFail) { $global:LASTEXITCODE = 1; return }
                if ($headChanges) { $script:apiHead = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' }
                if ($baseChanges) { $script:apiBase = 'dddddddddddddddddddddddddddddddddddddddd' }
                if ($secondPageCount -eq 0) { return '[]' }
                return '[{"filename":"spec/101.md","status":"modified"}]'
            }
            default { throw "Unexpected API request: $($args -join ' ')" }
        }
    }
    $apiParameters = @{ Action = 'classify-pr'; Repository = 'example/project'; PullNumber = 1; ExpectedHeadSha = $apiHead; ExpectedBaseSha = $apiBase; ChangedFilesCount = 101; RepositoryPath = $testRoot }
    try {
        Assert ((& $gate @apiParameters) -ceq 'mode=pure_docs') '完整分页文档列表应通过'
        $missingBase = $apiParameters.Clone(); $missingBase.Remove('ExpectedBaseSha')
        Assert ((& $gate @missingBase) -ceq 'mode=code') '缺少 ExpectedBaseSha 必须执行代码验证'
        $secondPageCount = 0
        Assert ((& $gate @apiParameters) -ceq 'mode=code') '分页返回数不符必须执行代码验证'
        $secondPageCount = 1
        $apiHead = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
        Assert ((& $gate @apiParameters) -ceq 'mode=code') 'HeadSha 不匹配必须执行代码验证'
        $apiHead = $apiParameters.ExpectedHeadSha
        $apiBase = 'dddddddddddddddddddddddddddddddddddddddd'
        Assert ((& $gate @apiParameters) -ceq 'mode=code') 'BaseSha 不匹配必须执行代码验证'
        $apiBase = $apiParameters.ExpectedBaseSha
        $headChanges = $true
        Assert ((& $gate @apiParameters) -ceq 'mode=code') '分页期间 HeadSha 变化必须执行代码验证'
        $headChanges = $false
        $apiHead = $apiParameters.ExpectedHeadSha
        $baseChanges = $true
        Assert ((& $gate @apiParameters) -ceq 'mode=code') '分页期间 BaseSha 变化必须执行代码验证'
        $baseChanges = $false
        $apiBase = $apiParameters.ExpectedBaseSha
        $pageFail = $true
        Assert ((& $gate @apiParameters) -ceq 'mode=code') '分页 API 失败必须执行代码验证'
        $pageFail = $false
        $apiFail = $true
        Assert ((& $gate @apiParameters) -ceq 'mode=code') 'API 失败必须执行代码验证'
    } finally { Remove-Item -LiteralPath Function:gh }

    foreach ($mode in @('pure_docs', 'code')) {
        $allowed = if ($mode -eq 'pure_docs') { @('success', 'skipped') } else { @('success') }
        foreach ($selection in @('success','skipped','failure','cancelled','')) {
            foreach ($verify in @('success','skipped','failure','cancelled','')) {
                $parameters = @{ Action = 'pr-gate'; ChangesResult = 'success'; Mode = $mode; ReleaseSelectionResult = $selection; VerifyResult = $verify }
                if ($selection -in $allowed -and $verify -in $allowed) { & $gate @parameters | Out-Null }
                else { Assert-Throws { & $gate @parameters } "PR gate 应拒绝 $mode/$selection/$verify" }
            }
        }
    }
    foreach ($bad in @('failure','cancelled','skipped','')) {
        Assert-Throws { & $gate -Action pr-gate -ChangesResult $bad -Mode pure_docs -ReleaseSelectionResult skipped -VerifyResult skipped } "changes=$bad 必须失败"
    }
    Assert-Throws { & $gate -Action pr-gate -ChangesResult success -Mode unknown -ReleaseSelectionResult success -VerifyResult success } '未知 PR 模式必须失败'
    Assert-Throws { & $gate -Action pr-gate -ChangesResult SUCCESS -Mode code -ReleaseSelectionResult success -VerifyResult success } '异常大小写状态必须失败'
    foreach ($profile in @('legacy-csharp','legacy-go','native')) {
        $allowedGo = if ($profile -eq 'legacy-csharp') { @('success','skipped') } else { @('success') }
        $allowedE2E = if ($profile -eq 'native') { @('success') } else { @('success','skipped') }
        foreach ($go in @('success','skipped','failure','cancelled','')) {
            foreach ($package in @('success','skipped','failure','cancelled','')) {
                foreach ($browser in @('success','skipped','failure','cancelled','')) {
                    $parameters = @{ Action = 'release-gate'; ReleaseProfile = $profile; GoTestResult = $go; PackageVerifyResult = $package; BrowserE2EResult = $browser }
                    if ($go -in $allowedGo -and $package -eq 'success' -and $browser -in $allowedE2E) { & $gate @parameters | Out-Null }
                    else { Assert-Throws { & $gate @parameters } "Release gate 应拒绝 $profile/$go/$package/$browser" }
                }
            }
        }
    }
    Assert-Throws { & $gate -Action release-gate -ReleaseProfile unknown -GoTestResult success -PackageVerifyResult success -BrowserE2EResult success } '未知发行类型必须失败'
    Write-Output '三档发布类型、PR 文档分类与两类门禁状态矩阵全部通过。'
    $global:LASTEXITCODE = 0
} finally {
    Pop-Location
    $resolvedTest = [IO.Path]::GetFullPath($testRoot)
    if (-not $resolvedTest.StartsWith($outputRoot + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase) -or [IO.Path]::GetFileName($resolvedTest) -notmatch '^\.release-[0-9a-f]{32}$') { throw '测试临时目录不在预期范围内' }
    if (Test-Path -LiteralPath $resolvedTest) { Remove-Item -LiteralPath $resolvedTest -Recurse -Force }
}

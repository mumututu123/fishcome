param(
    [ValidateSet('local', 'lan')][string]$Mode = 'local',
    [int[]]$Stages = @(50, 200, 500),
    [string[]]$Peers = @(),
    [string]$ArchivePath = '',
    [string]$ReportPath = '',
    [ValidateRange(2, 16)][int]$ClusterNodes = 6,
    [ValidateRange(1024, 65000)][int]$BasePort = 39851,
    [ValidateRange(1, 50)][int]$ConcurrentDownloads = 20
)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.IO.Compression.FileSystem
Add-Type -AssemblyName System.Net.Http

$projectRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$outputDir = Join-Path $projectRoot 'test-output'
if (-not (Test-Path -LiteralPath $outputDir)) {
    New-Item -ItemType Directory -Path $outputDir -Force | Out-Null
}
if (-not $ReportPath) {
    $stamp = (Get-Date).ToString('yyyyMMdd-HHmmss')
    $ReportPath = Join-Path $outputDir "lan-scale-verify-$Mode-$stamp.json"
}

function Get-Percentile {
    param([double[]]$Values, [double]$Percentile)
    if (-not $Values -or $Values.Count -eq 0) { return 0.0 }
    $sorted = @($Values | Sort-Object)
    $index = [Math]::Ceiling(($sorted.Count * $Percentile) / 100.0) - 1
    if ($index -lt 0) { $index = 0 }
    if ($index -ge $sorted.Count) { $index = $sorted.Count - 1 }
    return [Math]::Round([double]$sorted[$index], 3)
}

$wsTypeDef = @'
using System;
using System.Collections.Generic;
using System.IO;
using System.IO.Compression;
using System.Net.WebSockets;
using System.Threading;
using System.Threading.Tasks;

public sealed class FishcomeZipVerifier {
    private static readonly uint[] CrcTable = BuildCrcTable();
    private static uint[] BuildCrcTable() {
        var t = new uint[256];
        for (uint i = 0; i < 256; i++) {
            uint c = i;
            for (int k = 0; k < 8; k++) c = ((c & 1) != 0) ? (0xEDB88320u ^ (c >> 1)) : (c >> 1);
            t[i] = c;
        }
        return t;
    }
    private static uint ComputeCrc32(Stream s) {
        uint crc = 0xFFFFFFFFu;
        var buf = new byte[8192];
        int n;
        while ((n = s.Read(buf, 0, buf.Length)) > 0) {
            for (int i = 0; i < n; i++) crc = CrcTable[(crc ^ buf[i]) & 0xFF] ^ (crc >> 8);
        }
        return crc ^ 0xFFFFFFFFu;
    }
    private static Dictionary<string, uint> ReadCentralDirectoryCrcs(byte[] zipBytes) {
        var crcs = new Dictionary<string, uint>(StringComparer.Ordinal);
        int eocd = -1;
        int minPos = Math.Max(0, zipBytes.Length - 65557);
        for (int i = zipBytes.Length - 22; i >= minPos; i--) {
            if (zipBytes[i] == 0x50 && zipBytes[i + 1] == 0x4B && zipBytes[i + 2] == 0x05 && zipBytes[i + 3] == 0x06) {
                eocd = i;
                break;
            }
        }
        if (eocd < 0) throw new InvalidDataException("ZIP missing EOCD");
        int cdSize = BitConverter.ToInt32(zipBytes, eocd + 12);
        int cdOffset = BitConverter.ToInt32(zipBytes, eocd + 16);
        if (cdOffset < 0 || cdSize < 0 || cdOffset + cdSize > zipBytes.Length) throw new InvalidDataException("ZIP invalid central directory bounds");
        int pos = cdOffset;
        int end = cdOffset + cdSize;
        while (pos < end) {
            if (pos + 46 > end || zipBytes[pos] != 0x50 || zipBytes[pos + 1] != 0x4B || zipBytes[pos + 2] != 0x01 || zipBytes[pos + 3] != 0x02) {
                throw new InvalidDataException("ZIP invalid central directory header");
            }
            uint crc = BitConverter.ToUInt32(zipBytes, pos + 16);
            int nameLen = BitConverter.ToUInt16(zipBytes, pos + 28);
            int extraLen = BitConverter.ToUInt16(zipBytes, pos + 30);
            int commentLen = BitConverter.ToUInt16(zipBytes, pos + 32);
            if (pos + 46 + nameLen + extraLen + commentLen > end) throw new InvalidDataException("ZIP truncated central directory entry");
            string name = System.Text.Encoding.UTF8.GetString(zipBytes, pos + 46, nameLen).Replace('\\', '/');
            crcs[name] = crc;
            pos += 46 + nameLen + extraLen + commentLen;
        }
        return crcs;
    }
    public static int VerifyZipCrcAndEntries(byte[] zipBytes, string[] requiredEntries) {
        var expectedCrcs = ReadCentralDirectoryCrcs(zipBytes);
        using (var ms = new MemoryStream(zipBytes, false))
        using (var zip = new ZipArchive(ms, ZipArchiveMode.Read, false)) {
            var present = new HashSet<string>(StringComparer.Ordinal);
            foreach (var entry in zip.Entries) {
                string name = entry.FullName.Replace('\\', '/');
                present.Add(name);
                uint expectedCrc;
                if (!expectedCrcs.TryGetValue(name, out expectedCrc)) {
                    throw new InvalidDataException("ZIP entry missing from central directory: " + name);
                }
                using (var s = entry.Open()) {
                    uint actualCrc = ComputeCrc32(s);
                    if (actualCrc != expectedCrc) {
                        throw new InvalidDataException(string.Format("ZIP CRC32 mismatch for {0}: expected 0x{1:X8}, got 0x{2:X8}", name, expectedCrc, actualCrc));
                    }
                }
            }
            foreach (var req in requiredEntries) {
                if (!present.Contains(req)) throw new InvalidDataException("ZIP missing required entry: " + req);
            }
            return present.Count;
        }
    }
}

public sealed class FishcomeWsDrain : IDisposable {
    private readonly ClientWebSocket _ws = new ClientWebSocket();
    private readonly CancellationTokenSource _cts = new CancellationTokenSource();
    private Task _reader;
    private int _poseFrames;
    private int _textFrames;
    public int PoseFrames { get { return Volatile.Read(ref _poseFrames); } }
    public int TextFrames { get { return Volatile.Read(ref _textFrames); } }
    public string LastError { get; private set; }

    public void Connect(string wsUrl, string origin, int timeoutMs) {
        _ws.Options.SetRequestHeader("Origin", origin);
        using (var ct = new CancellationTokenSource(timeoutMs)) {
            _ws.ConnectAsync(new Uri(wsUrl), ct.Token).GetAwaiter().GetResult();
            var sub = System.Text.Encoding.UTF8.GetBytes("{\"kind\":\"subscribe\"}");
            _ws.SendAsync(new ArraySegment<byte>(sub), WebSocketMessageType.Text, true, ct.Token).GetAwaiter().GetResult();
        }
        _reader = Task.Run(async () => {
            var buf = new byte[65536];
            try {
                while (!_cts.IsCancellationRequested && _ws.State == WebSocketState.Open) {
                    var res = await _ws.ReceiveAsync(new ArraySegment<byte>(buf), _cts.Token).ConfigureAwait(false);
                    if (res.MessageType == WebSocketMessageType.Close) break;
                    if (res.EndOfMessage) {
                        if (res.MessageType == WebSocketMessageType.Binary) Interlocked.Increment(ref _poseFrames);
                        else if (res.MessageType == WebSocketMessageType.Text) Interlocked.Increment(ref _textFrames);
                    }
                }
            } catch (Exception ex) {
                LastError = ex.Message;
            }
        });
    }

    public void Dispose() {
        try { _cts.Cancel(); } catch { }
        try {
            if (_ws.State == WebSocketState.Open) {
                using (var ct = new CancellationTokenSource(1000)) {
                    _ws.CloseAsync(WebSocketCloseStatus.NormalClosure, "done", ct.Token).GetAwaiter().GetResult();
                }
            }
        } catch { }
        try { if (_reader != null) _reader.Wait(1000); } catch { }
        try { _ws.Dispose(); } catch { }
        try { _cts.Dispose(); } catch { }
    }
}
'@
if (-not ('FishcomeZipVerifier' -as [type]) -or -not ('FishcomeWsDrain' -as [type])) {
    Add-Type -TypeDefinition $wsTypeDef -Language CSharp -ReferencedAssemblies @('System.IO.Compression', 'System.IO.Compression.FileSystem')
}

function Test-ZipBytes {
    param([byte[]]$Bytes, [bool]$IsWindows)
    $exeName = if ($IsWindows) { '鱼来.exe' } else { 'fishcome' }
    $required = [string[]]@($exeName, 'join.json', 'www/index.html', 'www/app.js', 'www/network.js', 'www/storage.js')
    return [FishcomeZipVerifier]::VerifyZipCrcAndEntries($Bytes, $required)
}

function Test-LoopbackHost {
    param([string]$HostName)
    if ([string]::IsNullOrWhiteSpace($HostName)) { return $true }
    $h = $HostName.Trim().Trim('[', ']').ToLowerInvariant()
    if ($h -eq 'localhost' -or $h -eq '::1' -or $h -eq '0.0.0.0' -or $h.StartsWith('127.')) { return $true }
    $ip = $null
    if ([Net.IPAddress]::TryParse($h, [ref]$ip)) {
        return [Net.IPAddress]::IsLoopback($ip)
    }
    return $false
}

if ($Mode -eq 'lan') {
    if (-not $Peers -or $Peers.Count -eq 0) {
        throw 'LAN mode requires -Peers (e.g. -Peers http://10.0.1.11:39241,http://10.0.2.22:39241)'
    }
    $client = New-Object System.Net.Http.HttpClient
    $client.Timeout = [TimeSpan]::FromSeconds(15)
    $peerResults = @()
    $latencies = @()
    $allOk = $true
    $versions = @{}
    $distinctNonLoopbackHosts = @{}
    try {
        foreach ($rawPeer in $Peers) {
            $base = $rawPeer.Trim().TrimEnd('/')
            if (-not ($base -match '^https?://')) {
                throw "Peer must be an http(s)://host:port URL (got '$rawPeer')"
            }
            $uri = [Uri]$base
            $entry = [ordered]@{
                url = $base
                host = $uri.Host
                isLoopback = (Test-LoopbackHost -HostName $uri.Host)
                reachable = $false
                healthMs = $null
                version = $null
                inviteOk = $false
                downloadBytes = $null
                downloadMs = $null
                downloadZipEntries = $null
                error = $null
            }
            try {
                $sw = [Diagnostics.Stopwatch]::StartNew()
                $healthJson = $client.GetStringAsync("$base/health").GetAwaiter().GetResult()
                $sw.Stop()
                $health = $healthJson | ConvertFrom-Json
                if (-not $health.ok) { throw 'health.ok is false' }
                $entry.reachable = $true
                $entry.healthMs = [Math]::Round($sw.Elapsed.TotalMilliseconds, 2)
                $entry.version = [string]$health.version
                $versions[$entry.version] = $true
                $latencies += $entry.healthMs

                $invJson = $client.GetStringAsync("$base/invite").GetAwaiter().GetResult()
                $inv = $invJson | ConvertFrom-Json
                $entry.inviteOk = ([string]$inv.invite).StartsWith('YL1.')
                if (-not $entry.inviteOk) { throw 'peer /invite did not return a valid YL1 invite' }

                $dlSw = [Diagnostics.Stopwatch]::StartNew()
                $zipBytes = $client.GetByteArrayAsync("$base/download.zip").GetAwaiter().GetResult()
                $dlSw.Stop()
                $entry.downloadBytes = $zipBytes.Length
                $entry.downloadMs = [Math]::Round($dlSw.Elapsed.TotalMilliseconds, 2)
                $isWin = ([IO.Path]::DirectorySeparatorChar -eq '\')
                $entry.downloadZipEntries = Test-ZipBytes -Bytes $zipBytes -IsWindows $isWin
                if (-not $entry.isLoopback) {
                    $distinctNonLoopbackHosts[$uri.Host.ToLowerInvariant()] = $true
                }
            } catch {
                $allOk = $false
                $entry.error = $_.Exception.Message
            }
            $peerResults += $entry
        }
    } finally { $client.Dispose() }

    $consistentVer = ($versions.Keys.Count -eq 1)
    $physicalVerified = ($allOk -and $consistentVer -and $distinctNonLoopbackHosts.Keys.Count -ge 2)
    $report = [ordered]@{
        mode = 'lan'
        recordedAt = (Get-Date).ToUniversalTime().ToString('o')
        peerCount = $Peers.Count
        distinctNonLoopbackHosts = $distinctNonLoopbackHosts.Keys.Count
        allReachable = $allOk
        consistentVersion = $consistentVer
        versions = @($versions.Keys)
        healthLatencyMs = [ordered]@{
            p50 = Get-Percentile -Values $latencies -Percentile 50
            p95 = Get-Percentile -Values $latencies -Percentile 95
            max = Get-Percentile -Values $latencies -Percentile 100
        }
        physicalOfficeLanVerified = $physicalVerified
        peers = $peerResults
    }
    $report | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $ReportPath -Encoding UTF8
    Write-Output "LAN probe report written: $ReportPath"
    if (-not $allOk) { throw 'One or more LAN peers failed verification' }
    if (-not $consistentVer) { throw "LAN peers reported inconsistent versions: $($versions.Keys -join ', ')" }
    exit 0
}

# Local verification mode: Go 50->200->500 mesh scale, 5,006-fish sim/protocol, and real multi-process launcher cluster chaos.
$isWindowsHost = ([IO.Path]::DirectorySeparatorChar -eq '\')
$platformSuffix = if ($isWindowsHost) { 'windows' } else { 'linux-amd64' }
$launcherName = if ($isWindowsHost) { '鱼来.exe' } else { 'fishcome' }

if (-not $ArchivePath) {
    $candidates = @(Get-ChildItem -LiteralPath (Join-Path $projectRoot 'dist') -Filter "fishcome-*-$platformSuffix.zip" -ErrorAction SilentlyContinue | Sort-Object LastWriteTime -Descending)
    if ($candidates.Count -eq 0) {
        throw "No release archive matching dist/fishcome-*-$platformSuffix.zip found; build first with ./build.ps1 or pass -ArchivePath"
    }
    $ArchivePath = $candidates[0].FullName
} else {
    $ArchivePath = [IO.Path]::GetFullPath($ArchivePath)
}

$prevGoCache = $env:GOCACHE
$prevCgo = $env:CGO_ENABLED
$verifyCache = Join-Path ([IO.Path]::GetTempPath()) 'fishcome-gocache-lan-verify'
New-Item -ItemType Directory -Path $verifyCache -Force | Out-Null

$goVersion = (& go version) -join ' '
$stageMap = @{ 50 = 'TestMeshScale50'; 200 = 'TestMeshScale200'; 500 = 'TestMeshScale500' }
$uniqueStages = @($Stages | Select-Object -Unique)
if ($uniqueStages.Count -eq 0) {
    throw 'Stages must contain at least one supported size (50, 200, 500)'
}
$meshTests = @()
foreach ($st in $uniqueStages) {
    if (-not $stageMap.ContainsKey($st)) {
        throw "Unsupported mesh stage: $st (supported: 50, 200, 500)"
    }
    $meshTests += $stageMap[$st]
}
$meshTests += @(
    'TestMeshRealTCPClusterFailover',
    'TestGossipBridgeKillHealsSplitSubmeshes',
    'TestGossipOnlineLeaseFailoverAcrossMesh',
    'TestGossipPullRepairFillsGapInOrder',
    'TestGossipLateJoinPastHistoryWindowDoesNotStall'
)
$meshRegex = '^(' + ($meshTests -join '|') + ')$'

Push-Location $projectRoot
try {
    $env:GOCACHE = $verifyCache
    $env:CGO_ENABLED = '0'

    Write-Output "[1/3] Running Go mesh scale stages ($($Stages -join ' -> ')) and failover suite..."
    $meshOutput = & go test -v -count=1 ./internal/mesh/... -run $meshRegex 2>&1
    if ($LASTEXITCODE -ne 0) {
        $meshOutput | ForEach-Object { Write-Output $_ }
        throw 'Go mesh scale/failover verification failed'
    }
    $meshLines = @($meshOutput | ForEach-Object { [string]$_ })

    $stageMetrics = @()
    $currentStage = $null
    foreach ($line in $meshLines) {
        if ($line -match '(\d+) nodes, (\d+) steps over ([0-9.]+)s: TX ([0-9.]+) KB/s, RX ([0-9.]+) KB/s, aggregate ([0-9.]+) KB/s, propagation P99 ([0-9.]+) ms') {
            $currentStage = [ordered]@{
                nodes = [int]$Matches[1]
                steps = [int]$Matches[2]
                durationSec = [double]$Matches[3]
                txKBps = [double]$Matches[4]
                rxKBps = [double]$Matches[5]
                aggregateKBps = [double]$Matches[6]
                propagationP99Ms = [double]$Matches[7]
                kill20PctNodes = $null
                leaderElectedMs = $null
                allSurvivorsReachedMs = $null
            }
            $stageMetrics += $currentStage
        } elseif ($currentStage -and $line -match '20% kill \((\d+) nodes including n000\): (\S+) elected and topology healed in ([0-9.]+) ms; all (\d+) survivors reached in ([0-9.]+) ms') {
            $currentStage.kill20PctNodes = [int]$Matches[1]
            $currentStage.leaderElectedMs = [double]$Matches[3]
            $currentStage.allSurvivorsReachedMs = [double]$Matches[5]
        }
    }
    $realTcpLine = ($meshLines | Where-Object { $_ -match 'real TCP \d+ nodes:' } | Select-Object -First 1)
    $bridgeKillLine = ($meshLines | Where-Object { $_ -match 'bridge kill:' } | Select-Object -First 1)
    if ($stageMetrics.Count -ne $uniqueStages.Count) {
        throw "Parsed $($stageMetrics.Count) mesh stage results, expected $($uniqueStages.Count)"
    }
    foreach ($sm in $stageMetrics) {
        if ($null -eq $sm.aggregateKBps -or $null -eq $sm.propagationP99Ms -or $null -eq $sm.allSurvivorsReachedMs) {
            throw "Incomplete mesh metrics parsed for stage $($sm.nodes)"
        }
    }
    if (-not $realTcpLine -or -not $bridgeKillLine) {
        throw 'Missing real TCP or bridge-kill failover log line from mesh verification'
    }

    Write-Output '[2/3] Running Go 5,006-fish sim, FCD1/FCP1, 30-day ecology, and merge scale checks...'
    $simOutput = & go test -v -count=1 -p 1 ./internal/sim/... -run '^(TestFullStep5000Latency|TestStepDelta5006SizeAndLatency|TestPoseFrame|TestEcology30DayStress|TestMergeScale)$' 2>&1
    if ($LASTEXITCODE -ne 0) {
        $simOutput | ForEach-Object { Write-Output $_ }
        throw 'Go sim scale verification failed'
    }
    $simLines = @($simOutput | ForEach-Object { [string]$_ })

    $benchOutput = & go test -run=^$ -bench=^BenchmarkSwim5000$ -benchmem ./internal/sim/... 2>&1
    if ($LASTEXITCODE -ne 0) {
        $benchOutput | ForEach-Object { Write-Output $_ }
        throw 'BenchmarkSwim5000 failed'
    }
    $benchLines = @($benchOutput | ForEach-Object { [string]$_ })

    $simMetrics = [ordered]@{
        fullStepMedianMs = $null
        fullStepP99Ms = $null
        swimNsPerOp = $null
        swimMsPerOp = $null
        swimBytesPerOp = $null
        swimAllocsPerOp = $null
        fcd1CompressedBytes = $null
        fcd1RawBytes = $null
        fcd1EncodeMs = $null
        fcp1MedianUs = $null
        ecology30DayPass = ($simLines -match '--- PASS: TestEcology30DayStress').Count -gt 0
        mergeScalePass = ($simLines -match '--- PASS: TestMergeScale').Count -gt 0
    }
    foreach ($line in $simLines) {
        if ($line -match 'full step median ([0-9.]+)(ms|µs|us),\s*P99 ([0-9.]+)(ms|µs|us)') {
            $simMetrics.fullStepMedianMs = if ($Matches[2] -eq 'ms') { [double]$Matches[1] } else { [Math]::Round([double]$Matches[1] / 1000.0, 4) }
            $simMetrics.fullStepP99Ms = if ($Matches[4] -eq 'ms') { [double]$Matches[3] } else { [Math]::Round([double]$Matches[3] / 1000.0, 4) }
        }
        if ($line -match 'mesh steady-state:\s*(\d+) bytes compressed,\s*(\d+) raw') {
            $simMetrics.fcd1CompressedBytes = [int]$Matches[1]
            $simMetrics.fcd1RawBytes = [int]$Matches[2]
        }
        if ($line -match 'mesh delta encode:\s*([0-9.]+)(ms|s)') {
            $simMetrics.fcd1EncodeMs = if ($Matches[2] -eq 'ms') { [double]$Matches[1] } else { [Math]::Round([double]$Matches[1] * 1000.0, 3) }
        }
        if ($line -match 'pose encode \+ decode median:\s*([0-9.]+)(µs|us|ms)') {
            $simMetrics.fcp1MedianUs = if ($Matches[2] -eq 'ms') { [Math]::Round([double]$Matches[1] * 1000.0, 2) } else { [double]$Matches[1] }
        }
    }
    foreach ($line in $benchLines) {
        if ($line -match 'BenchmarkSwim5000\S*\s+\d+\s+([0-9.]+)\s+ns/op\s+(\d+)\s+B/op\s+(\d+)\s+allocs/op') {
            $simMetrics.swimNsPerOp = [double]$Matches[1]
            $simMetrics.swimMsPerOp = [Math]::Round([double]$Matches[1] / 1000000.0, 4)
            $simMetrics.swimBytesPerOp = [int]$Matches[2]
            $simMetrics.swimAllocsPerOp = [int]$Matches[3]
        }
    }
    foreach ($reqKey in @('fullStepMedianMs', 'fullStepP99Ms', 'swimMsPerOp', 'fcd1CompressedBytes', 'fcp1MedianUs')) {
        if ($null -eq $simMetrics[$reqKey]) {
            throw "Failed to parse required sim metric: $reqKey"
        }
    }
    if (-not $simMetrics.ecology30DayPass -or -not $simMetrics.mergeScalePass) {
        throw 'Sim 30-day ecology or 2x2500 merge scale test did not report PASS'
    }

    Write-Output "[3/3] Running real $ClusterNodes-process Go launcher loopback cluster, failover, rejoin & $ConcurrentDownloads-way /download.zip check..."
    $distRoot = Join-Path $projectRoot 'dist'
    $clusterRoot = Join-Path $distRoot ('.lan-verify-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $clusterRoot -Force | Out-Null

    $nodes = @()
    $http = New-Object System.Net.Http.HttpClient
    $http.Timeout = [TimeSpan]::FromSeconds(20)
    try {
        function Invoke-NodeJson {
            param([hashtable]$Node, [string]$Method, [string]$Path, $Body = $null)
            $req = New-Object System.Net.Http.HttpRequestMessage($Method, ($Node.base + $Path))
            if ($Node.token) {
                $req.Headers.Add('X-Fishcome-Token', $Node.token)
            }
            if ($null -ne $Body) {
                $json = $Body | ConvertTo-Json -Depth 6 -Compress
                $req.Content = New-Object System.Net.Http.StringContent($json, [Text.Encoding]::UTF8, 'application/json')
            }
            $resp = $http.SendAsync($req).GetAwaiter().GetResult()
            $text = $resp.Content.ReadAsStringAsync().GetAwaiter().GetResult()
            $req.Dispose()
            if (-not $resp.IsSuccessStatusCode) {
                throw "HTTP $([int]$resp.StatusCode) $Method $($Node.base)$Path -> $text"
            }
            return ($text | ConvertFrom-Json)
        }

        function Start-ClusterNode {
            param([hashtable]$Node)
            $procOpts = @{}
            if ($isWindowsHost) { $procOpts.WindowStyle = 'Hidden' }
            $argsList = @('--headless', '--loopback', '--port', $Node.port, '--data-dir', ('"' + $Node.dataDir + '"'))
            $Node.proc = Start-Process -FilePath $Node.exe -ArgumentList $argsList -WorkingDirectory $Node.dir -PassThru @procOpts
            $deadline = [DateTime]::UtcNow.AddSeconds(20)
            $healthy = $false
            while ([DateTime]::UtcNow -lt $deadline) {
                if ($Node.proc.HasExited) { throw "Launcher $($Node.index) exited prematurely" }
                try {
                    $h = Invoke-RestMethod -Uri "$($Node.base)/health" -TimeoutSec 2
                    if ($h.ok) { $healthy = $true; break }
                } catch { }
                Start-Sleep -Milliseconds 150
            }
            if (-not $healthy) { throw "Launcher $($Node.index) failed /health" }
            $meta = Invoke-RestMethod -Uri "$($Node.base)/local/meta" -TimeoutSec 5
            $Node.token = [string]$meta.token
            $Node.ws = New-Object FishcomeWsDrain
            $Node.ws.Connect("ws://127.0.0.1:$($Node.port)/ws", $Node.base, 10000)
        }

        for ($i = 0; $i -lt $ClusterNodes; $i++) {
            $port = $BasePort + $i
            $dir = Join-Path $clusterRoot "node-$i"
            [IO.Compression.ZipFile]::ExtractToDirectory($ArchivePath, $dir)
            $node = @{
                index = $i
                port = $port
                base = "http://127.0.0.1:$port"
                dir = $dir
                dataDir = Join-Path $dir 'data'
                exe = Join-Path $dir $launcherName
                proc = $null
                ws = $null
                token = $null
                invite = $null
                nodeId = $null
            }
            # Register before starting so finally always terminates and cleans up on any startup error.
            $nodes += $node
            Start-ClusterNode -Node $node
            $inv = Invoke-RestMethod -Uri "$($node.base)/invite" -TimeoutSec 5
            if (-not ([string]$inv.invite).StartsWith('YL1.')) { throw "Node $i invite invalid" }
            $node.invite = [string]$inv.invite
            $null = Invoke-NodeJson -Node $node -Method 'POST' -Path '/local/world/nick' -Body @{ nick = "压测节点$i" }
        }

        # Bootstrap a chain with real YL1 invites (just like real colleagues) and let gossip mesh replenish neighbors automatically.
        $mergeSw = [Diagnostics.Stopwatch]::StartNew()
        for ($i = 1; $i -lt $ClusterNodes; $i++) {
            $seed = $nodes[$i - 1]
            try {
                $null = Invoke-NodeJson -Node $nodes[$i] -Method 'POST' -Path '/local/world/connect' -Body @{ invite = $seed.invite }
            } catch {
                if ($_.Exception.Message -notmatch 'duplicate peer') { throw }
            }
        }

        $deadline = [DateTime]::UtcNow.AddSeconds(30)
        $leaderId = $null
        while ([DateTime]::UtcNow -lt $deadline) {
            $leaders = @()
            $rootCounts = @()
            $allConnected = $true
            foreach ($n in $nodes) {
                $p = Invoke-NodeJson -Node $n -Method 'GET' -Path '/local/world/peers'
                $s = Invoke-NodeJson -Node $n -Method 'GET' -Path '/local/world/state'
                $n.nodeId = [string]$p.nodeId
                if (-not $p.leaderId -or @($p.peers).Count -lt 1) { $allConnected = $false }
                $leaders += [string]$p.leaderId
                $rootCounts += @($s.roots.PSObject.Properties).Count
            }
            $uniqLeaders = @($leaders | Select-Object -Unique)
            if ($allConnected -and $uniqLeaders.Count -eq 1 -and (@($rootCounts | Where-Object { $_ -lt $ClusterNodes }).Count -eq 0)) {
                $leaderId = $uniqLeaders[0]
                break
            }
            Start-Sleep -Milliseconds 250
        }
        $mergeSw.Stop()
        if (-not $leaderId) { throw "Cluster failed to converge $ClusterNodes independent worlds and elect a single leader" }

        # Verify pre-failover chat propagation across all nodes.
        $chatPre = "m4-pre-failover-$([Guid]::NewGuid().ToString('N').Substring(0,8))"
        $chatSw = [Diagnostics.Stopwatch]::StartNew()
        $null = Invoke-NodeJson -Node $nodes[0] -Method 'POST' -Path '/local/world/chat' -Body @{ text = $chatPre; nick = '压测节点0' }
        $deadline = [DateTime]::UtcNow.AddSeconds(15)
        $preChatOk = $false
        while ([DateTime]::UtcNow -lt $deadline) {
            $missing = 0
            foreach ($n in $nodes) {
                $st = Invoke-NodeJson -Node $n -Method 'GET' -Path '/local/world/state'
                $found = $false
                foreach ($prop in $st.chats.PSObject.Properties) {
                    if ($prop.Value.body.text -eq $chatPre) { $found = $true; break }
                }
                if (-not $found) { $missing++ }
            }
            if ($missing -eq 0) { $preChatOk = $true; break }
            Start-Sleep -Milliseconds 150
        }
        $chatSw.Stop()
        if (-not $preChatOk) { throw 'Pre-failover chat did not reach all cluster nodes' }

        # Capture real OS process RSS (WorkingSet64 and OS-tracked PeakWorkingSet64).
        $rssList = @()
        $peakRssList = @()
        foreach ($n in $nodes) {
            $n.proc.Refresh()
            $rssList += [Math]::Round($n.proc.WorkingSet64 / 1MB, 2)
            $peakRssList += [Math]::Round($n.proc.PeakWorkingSet64 / 1MB, 2)
        }

        # Run concurrent /download.zip stress + true ZIP CRC32 integrity check against live node 0.
        $dlSw = [Diagnostics.Stopwatch]::StartNew()
        $dlTasks = @()
        for ($k = 0; $k -lt $ConcurrentDownloads; $k++) {
            $dlTasks += $http.GetByteArrayAsync("$($nodes[0].base)/download.zip")
        }
        [Threading.Tasks.Task]::WaitAll($dlTasks)
        $dlSw.Stop()
        $zipSizeBytes = $dlTasks[0].Result.Length
        foreach ($task in $dlTasks) {
            $null = Test-ZipBytes -Bytes $task.Result -IsWindows $isWindowsHost
        }
        $nodes[0].proc.Refresh()
        $rssAfterDownloadsMB = [Math]::Round($nodes[0].proc.WorkingSet64 / 1MB, 2)
        $peakRssAfterDownloadsMB = [Math]::Round($nodes[0].proc.PeakWorkingSet64 / 1MB, 2)

        # Real leader crash failover: kill current leader process, verify new leader + post-failover chat.
        $leaderNode = ($nodes | Where-Object { $_.nodeId -eq $leaderId } | Select-Object -First 1)
        if (-not $leaderNode) { $leaderNode = $nodes[0] }
        $survivors = @($nodes | Where-Object { $_.index -ne $leaderNode.index })

        $failoverSw = [Diagnostics.Stopwatch]::StartNew()
        $leaderNode.ws.Dispose()
        $leaderNode.ws = $null
        Stop-Process -Id $leaderNode.proc.Id -Force
        $null = $leaderNode.proc.WaitForExit(5000)

        $newLeaderId = $null
        $deadline = [DateTime]::UtcNow.AddSeconds(20)
        while ([DateTime]::UtcNow -lt $deadline) {
            $leaders = @()
            foreach ($n in $survivors) {
                $p = Invoke-NodeJson -Node $n -Method 'GET' -Path '/local/world/peers'
                if ($p.leaderId -and $p.leaderId -ne $leaderId) { $leaders += [string]$p.leaderId }
            }
            $uniq = @($leaders | Select-Object -Unique)
            if ($leaders.Count -eq $survivors.Count -and $uniq.Count -eq 1) {
                $newLeaderId = $uniq[0]
                break
            }
            Start-Sleep -Milliseconds 200
        }
        if (-not $newLeaderId) { throw "Survivors failed to elect a new leader after killing node $($leaderNode.index)" }

        $chatPost = "m4-post-failover-$([Guid]::NewGuid().ToString('N').Substring(0,8))"
        $null = Invoke-NodeJson -Node $survivors[0] -Method 'POST' -Path '/local/world/chat' -Body @{ text = $chatPost; nick = "压测节点$($survivors[0].index)" }
        $deadline = [DateTime]::UtcNow.AddSeconds(15)
        $postChatOk = $false
        while ([DateTime]::UtcNow -lt $deadline) {
            $missing = 0
            foreach ($n in $survivors) {
                $st = Invoke-NodeJson -Node $n -Method 'GET' -Path '/local/world/state'
                $found = $false
                foreach ($prop in $st.chats.PSObject.Properties) {
                    if ($prop.Value.body.text -eq $chatPost) { $found = $true; break }
                }
                if (-not $found) { $missing++ }
            }
            if ($missing -eq 0) { $postChatOk = $true; break }
            Start-Sleep -Milliseconds 150
        }
        $failoverSw.Stop()
        if (-not $postChatOk) { throw 'Post-failover chat did not reach all surviving nodes' }

        # Restart killed leader with original isolated dataDir and verify true automatic daemon rejoin (no manual connect).
        $rejoinSw = [Diagnostics.Stopwatch]::StartNew()
        Start-ClusterNode -Node $leaderNode
        $restartedPeers = Invoke-NodeJson -Node $leaderNode -Method 'GET' -Path '/local/world/peers'
        if (@($restartedPeers.known).Count -eq 0) { throw 'Restarted leader lost persisted known peers after crash' }
        $deadline = [DateTime]::UtcNow.AddSeconds(20)
        $rejoinOk = $false
        while ([DateTime]::UtcNow -lt $deadline) {
            $st = Invoke-NodeJson -Node $leaderNode -Method 'GET' -Path '/local/world/state'
            $hasPre = $false; $hasPost = $false
            foreach ($prop in $st.chats.PSObject.Properties) {
                if ($prop.Value.body.text -eq $chatPre) { $hasPre = $true }
                if ($prop.Value.body.text -eq $chatPost) { $hasPost = $true }
            }
            if ($hasPre -and $hasPost) { $rejoinOk = $true; break }
            Start-Sleep -Milliseconds 200
        }
        $rejoinSw.Stop()
        if (-not $rejoinOk) { throw 'Restarted leader did not auto-rejoin and catch up post-failover chat' }

        $poseTotal = 0
        foreach ($n in $nodes) {
            if ($n.ws) { $poseTotal += $n.ws.PoseFrames }
        }
        if ($poseTotal -lt $ClusterNodes) { throw "Expected live FCP1 binary pose frames over /ws (got $poseTotal)" }

        $clusterMetrics = [ordered]@{
            processCount = $ClusterNodes
            archivePath = $ArchivePath
            mergeAndElectionMs = [Math]::Round($mergeSw.Elapsed.TotalMilliseconds, 1)
            preFailoverChatMs = [Math]::Round($chatSw.Elapsed.TotalMilliseconds, 1)
            leaderKilledIndex = $leaderNode.index
            oldLeader = $leaderId
            newLeader = $newLeaderId
            failoverAndPostChatMs = [Math]::Round($failoverSw.Elapsed.TotalMilliseconds, 1)
            leaderRestartAutoRejoinMs = [Math]::Round($rejoinSw.Elapsed.TotalMilliseconds, 1)
            perProcessRssMB = $rssList
            perProcessPeakRssMB = $peakRssList
            maxProcessRssMB = [Math]::Round((($rssList | Measure-Object -Maximum).Maximum), 2)
            maxProcessPeakRssMB = [Math]::Round((($peakRssList | Measure-Object -Maximum).Maximum), 2)
            concurrentDownloads = $ConcurrentDownloads
            concurrentDownloadsTotalMs = [Math]::Round($dlSw.Elapsed.TotalMilliseconds, 1)
            downloadZipBytes = $zipSizeBytes
            node0RssAfterDownloadsMB = $rssAfterDownloadsMB
            node0PeakRssMB = $peakRssAfterDownloadsMB
            wsBinaryPoseFramesReceived = $poseTotal
        }
    } finally {
        $http.Dispose()
        foreach ($n in $nodes) {
            if ($n.ws) { $n.ws.Dispose() }
            if ($n.proc) {
                try {
                    if (-not $n.proc.HasExited) {
                        Stop-Process -Id $n.proc.Id -Force -ErrorAction SilentlyContinue
                        $null = $n.proc.WaitForExit(5000)
                    }
                } catch { }
                $n.proc.Dispose()
            }
        }
        if (Test-Path -LiteralPath $clusterRoot) {
            Remove-Item -LiteralPath $clusterRoot -Recurse -Force -ErrorAction SilentlyContinue
        }
    }

    $report = [ordered]@{
        mode = 'local'
        recordedAt = (Get-Date).ToUniversalTime().ToString('o')
        host = [ordered]@{
            os = [Environment]::OSVersion.VersionString
            processors = [Environment]::ProcessorCount
            goVersion = $goVersion
        }
        physicalOfficeLanVerified = $false
        pendingPhysicalLanChecks = @(
            '50 -> 200 -> 500 real office PCs across VLAN and Wi-Fi segments on TCP 39241',
            'Mixed Chrome, Edge and Firefox browsers including low-end iGPU and CPU-fallback machines',
            'Real multi-machine hot-update propagation and long-running soak'
        )
        meshStages = $stageMetrics
        meshRealTcp20FailoverLog = $realTcpLine
        meshBridgeKillLog = $bridgeKillLine
        sim5006 = $simMetrics
        multiProcessCluster = $clusterMetrics
    }
    $report | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $ReportPath -Encoding UTF8
    Write-Output "Local scale verification PASSED. Report: $ReportPath"
} finally {
    Pop-Location
    $env:GOCACHE = $prevGoCache
    $env:CGO_ENABLED = $prevCgo
}

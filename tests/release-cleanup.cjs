const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs');
const path = require('node:path');
const { setTimeout: pause } = require('node:timers/promises');

const windows = process.platform === 'win32';

function runPowerShell(command, env) {
  return execFileSync(windows ? 'powershell.exe' : 'pwsh', ['-NoProfile', '-NonInteractive', '-Command', command], {
    encoding: 'utf8', windowsHide: true, stdio: 'pipe', env: { ...process.env, ...env }
  }).trim();
}

function windowsUpdateOwners(launches) {
  const owners = {};
  for (const [port, directory] of launches) {
    let entries;
    try {
      entries = fs.readdirSync(directory, { withFileTypes: true });
    } catch (error) {
      if (error.code === 'ENOENT') continue;
      throw error;
    }
    for (const entry of entries) {
      if (!entry.isDirectory() || !/^\.update-[a-f0-9]{32}$/.test(entry.name)) continue;
      let pid;
      try {
        pid = Number(fs.readFileSync(path.join(directory, entry.name, '.owner'), 'utf8'));
      } catch (error) {
        if (error.code !== 'ENOENT') throw error;
      }
      if (Number.isSafeInteger(pid) && pid > 0) (owners[port] ||= []).push(pid);
    }
  }
  return owners;
}

function runningLaunchers(root, launches, launcherName) {
  if (windows) {
    const launchPorts = [...launches.keys()].map(Number).filter(p => Number.isSafeInteger(p) && p > 0);
    const output = runPowerShell(String.raw`
      $prefix = $env:TIDE_FIXTURE_ROOT + [IO.Path]::DirectorySeparatorChar
      $dirMarker = '\' + $env:TIDE_FIXTURE_DIRNAME + '\'
      foreach ($proc in (Get-Process -ErrorAction Stop)) {
        $procPath = $null
        try { $procPath = $proc.Path } catch { }
        if ($procPath -and ($procPath.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase) -or $procPath.IndexOf($dirMarker, [StringComparison]::OrdinalIgnoreCase) -ge 0)) { $proc.Id }
      }
      $owners = ConvertFrom-Json -InputObject $env:TIDE_FIXTURE_OWNERS
      $ports = @(ConvertFrom-Json -InputObject $env:TIDE_FIXTURE_PORTS)
      if (@($owners.PSObject.Properties).Count -gt 0 -or $ports.Count -gt 0) {
        # netstat exposes the listener's owning PID without requiring a CIM session.
        $listeners = & netstat.exe -ano -p TCP
        if ($LASTEXITCODE -ne 0) { throw 'Cannot read TCP listeners' }
        foreach ($listener in $listeners) {
          if ($listener -notmatch '^\s*TCP\s+127\.0\.0\.1:(\d+)\s+0\.0\.0\.0:0\s+\S+\s+(\d+)\s*$') { continue }
          $portNum = [int]$Matches[1]
          $recorded = $owners.PSObject.Properties[$Matches[1]].Value
          $listenerPID = [int]$Matches[2]
          if ($recorded -contains $listenerPID) {
            $listenerPID
          } elseif ($ports -contains $portNum) {
            $p = Get-Process -Id $listenerPID -ErrorAction SilentlyContinue
            if ($p -and $p.ProcessName -eq $env:TIDE_FIXTURE_PROCESS) { $listenerPID }
          }
        }
      }
    `, {
      TIDE_FIXTURE_ROOT: root,
      TIDE_FIXTURE_DIRNAME: path.basename(root),
      TIDE_FIXTURE_PROCESS: path.parse(launcherName).name,
      TIDE_FIXTURE_OWNERS: JSON.stringify(windowsUpdateOwners(launches)),
      TIDE_FIXTURE_PORTS: JSON.stringify(launchPorts)
    });
    return output ? [...new Set(output.split(/\s+/).map(Number))] : [];
  }
  return fs.readdirSync('/proc').filter(name => /^\d+$/.test(name)).flatMap(pid => {
    try {
      const exe = fs.readlinkSync(`/proc/${pid}/exe`);
      if (exe.startsWith(root + path.sep) && path.basename(exe.replace(/ \(deleted\)$/, '')) === launcherName) return [Number(pid)];
    } catch { }
    return [];
  });
}

async function cleanupReleaseFixtures({ root, parent, children, launches, launcherName }) {
  await Promise.all(children.map(async child => {
    if (!child.pid || child.exitCode !== null || child.signalCode !== null) return;
    const exited = once(child, 'exit', { signal: AbortSignal.timeout(10000) });
    child.kill();
    await exited;
  }));
  assert.equal(fs.realpathSync(root), root);
  assert.equal(path.dirname(root), parent);
  assert.match(path.basename(root), /^fishcome-e2e-[a-z0-9]+$/i);
  const processDeadline = Date.now() + 10000;
  const removeDeadline = Date.now() + 25000;
  for (;;) {
    const pids = runningLaunchers(root, launches, launcherName);
    for (const pid of pids) {
      try { process.kill(pid); } catch (error) { if (error.code !== 'ESRCH') throw error; }
    }
    if (!pids.length) {
      if (!windows) {
        fs.rmSync(root, { recursive: true });
        break;
      }
      try {
        runPowerShell(`
          $ErrorActionPreference = 'Stop'
          try {
            Remove-Item -LiteralPath $env:TIDE_FIXTURE_ROOT -Recurse -Force
          } catch [System.IO.IOException], [System.UnauthorizedAccessException] {
            if (Test-Path -LiteralPath $env:TIDE_FIXTURE_ROOT) {
              Write-Error $_ -ErrorAction Continue
              exit 23
            }
          }
        `, { TIDE_FIXTURE_ROOT: root });
        break;
      } catch (error) {
        if (error.status !== 23 || Date.now() >= removeDeadline) {
          if (error.status === 23) {
            try {
              const diag = runPowerShell(String.raw`
                $items = @(Get-ChildItem -LiteralPath $env:TIDE_FIXTURE_ROOT -Recurse -Force -ErrorAction SilentlyContinue | ForEach-Object { "$($_.FullName) [$($_.Attributes)]" })
                $procs = @(Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.ProcessName -eq $env:TIDE_FIXTURE_PROCESS } | ForEach-Object { $p = $null; try { $p = $_.Path } catch {}; "$($_.Id):$($_.ProcessName):$p" })
                $ports = @(ConvertFrom-Json -InputObject $env:TIDE_FIXTURE_PORTS)
                $nets = @(& netstat.exe -ano -p TCP | Where-Object { foreach ($pt in $ports) { if ($_ -match ":$pt\s") { return $true } }; return $false })
                "ITEMS=$($items -join '; ') | PROCS=$($procs -join '; ') | NETS=$($nets -join '; ')"
              `, {
                TIDE_FIXTURE_ROOT: root,
                TIDE_FIXTURE_PROCESS: path.parse(launcherName).name,
                TIDE_FIXTURE_PORTS: JSON.stringify([...launches.keys()].map(Number))
              });
              console.error('cleanupReleaseFixtures diag:', diag);
            } catch { }
          }
          throw error;
        }
      }
    } else if (Date.now() >= processDeadline) {
      throw new Error(`测试启动器退出超时，目录 ${root}`);
    }
    await pause(200);
  }
}

module.exports = { cleanupReleaseFixtures };

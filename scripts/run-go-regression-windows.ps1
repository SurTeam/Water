param([string]$Output, [switch]$Desktop)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
Set-Location $root
if (!$Output) { $Output = Join-Path $root ('target/test-runs/windows-native-' + [guid]::NewGuid().ToString('N')) }
New-Item -ItemType Directory -Force $Output | Out-Null
$Output = (Resolve-Path $Output).Path
$env:WATER_WINDOWS_SERVER_BINARY = Join-Path $root 'target/go-windows/dev/amd64/package/water-srv-dev.exe'
if (!(Test-Path $env:WATER_WINDOWS_SERVER_BINARY)) { throw 'Build the native dev package before running regressions' }
# Portable suites run in full (including pure-Go *_proof_test.go suites).
# Unix shell, Unix updater and macOS shortcut fixtures stay in the host
# regression; Windows behavior has native equivalents plus portable proofs.
$checks = @()
foreach ($package in @('goagent','gobridge','goclient','goconfig','gomodel','goplatform','goprotocol','gopty','gosupervisor','goterminal','govt','xterm')) {
    $checks += @{ name = $package; target = "./internal/$package"; pattern = '.' }
}
$checks += @{ name = 'goremote'; target = './internal/goremote'; pattern = '^TestNativeSSH(Config|Host|Accept|Lease)|^TestPowerShell' }
$checks += @{ name = 'goserver'; target = './internal/goserver'; pattern = '^TestWindows|^TestWebAutostart|^TestWebAuthorization|^TestWebPairing|^TestWebRevocation|^TestWebSingleHTTPS|^TestWebTLSImport|^Test.*Proof' }
$checks += @{ name = 'goui'; target = './internal/goui'; pattern = '^TestWindows|^TestSelectedLocalTLS|^TestWebAutostart|^TestWebPairing|^Test.*Proof' }
$checks += @{ name = 'gotui'; target = './internal/gotui'; pattern = '^Test.*Proof' }
$checks += @{ name = 'goupdate'; target = './internal/goupdate'; pattern = '^TestWindows|^Test.*Proof' }
$checks += @{ name = 'cmd-water-proof'; target = './cmd/water'; pattern = '^Test.*Proof' }
$results = @()
$go = (Get-Command go -ErrorAction Stop).Source
foreach ($check in $checks) {
    $name = $check.name
    $log = Join-Path $Output "$name.jsonl"
    $errors = Join-Path $Output "$name.stderr.log"
    $process = Start-Process -FilePath $go -ArgumentList @('test',$check.target,"-run=$($check.pattern)",'-json','-count=1','-timeout=60s') -NoNewWindow -Wait -PassThru -RedirectStandardOutput $log -RedirectStandardError $errors
    $events = @(Get-Content $log | ForEach-Object { $_ | ConvertFrom-Json })
    $passed = @($events | Where-Object { $_.Action -eq 'pass' -and $_.Test }).Count
    $skipped = @($events | Where-Object { $_.Action -eq 'skip' -and $_.Test } | ForEach-Object { $_.Test })
    $results += @{ package = $name; exit_code = $process.ExitCode; passed_tests = $passed; skipped_tests = $skipped; log = $log; stderr = $errors }
    $results | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $Output 'summary.json')
    if ($process.ExitCode -or !$passed) { throw "Native Windows regression failed or ran no tests: $name ($log)" }
}
# Run //go:build formal Z3/SMT proofs when z3 is available (or fail when required).
$z3 = Get-Command z3 -ErrorAction SilentlyContinue
if ($z3) {
    $log = Join-Path $Output 'formal-z3.jsonl'
    $errors = Join-Path $Output 'formal-z3.stderr.log'
    $formalArgs = @('test','-tags=formal','-json','-count=1','-timeout=60s','-run=^Test(ConfigProof|HistoryProof|PasteFormalProof|GUIProofs)$','./internal/goconfig','./internal/gosupervisor','./internal/gotui','./internal/goui','./scripts/formal')
    $process = Start-Process -FilePath $go -ArgumentList $formalArgs -NoNewWindow -Wait -PassThru -RedirectStandardOutput $log -RedirectStandardError $errors
    $events = @(Get-Content $log | ForEach-Object { $_ | ConvertFrom-Json })
    $passed = @($events | Where-Object { $_.Action -eq 'pass' -and $_.Test }).Count
    $skipped = @($events | Where-Object { $_.Action -eq 'skip' -and $_.Test } | ForEach-Object { $_.Test })
    $results += @{ package = 'formal-z3'; exit_code = $process.ExitCode; passed_tests = $passed; skipped_tests = $skipped; log = $log; stderr = $errors }
    $results | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $Output 'summary.json')
    if ($process.ExitCode -or $passed -lt 5) { throw "Formal Z3/SMT proof suite failed or missed tests: passed=$passed ($log)" }
} elseif ($env:WATER_REQUIRE_FORMAL -eq '1') {
    throw 'WATER_REQUIRE_FORMAL=1 is set, but z3 was not found in PATH'
} else {
    Write-Host 'SKIP formal Z3/SMT proofs: z3 not found in PATH (set WATER_REQUIRE_FORMAL=1 to require)'
    $results += @{ package = 'formal-z3'; exit_code = 0; passed_tests = 0; skipped_tests = @('z3 not found in PATH') }
    $results | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $Output 'summary.json')
}
if ($Desktop) { & "$PSScriptRoot/run-windows-desktop-test.ps1" -Output (Join-Path $Output 'desktop') }

# Copyright 2026 Valentyn Shybanov
# SPDX-License-Identifier: Apache-2.0
#
# Installs the daemon for real, as a user and then as a Windows service, and
# uses it. It changes the machine: run it only on a disposable CI runner.
$ErrorActionPreference = 'Stop'
if ($env:GITHUB_ACTIONS -ne 'true') { throw 'CI only' }

function Invoke-Checked {
    param([string]$Exe, [Parameter(ValueFromRemainingArguments)]$Rest)
    & $Exe @Rest
    if ($LASTEXITCODE -ne 0) { throw "$Exe $Rest failed with $LASTEXITCODE" }
}

function Wait-Daemon($rlease) {
    foreach ($i in 1..50) {
        & $rlease version *> $null
        if ($LASTEXITCODE -eq 0) { return }
        Start-Sleep -Milliseconds 200
    }
    Get-Content "$env:ProgramData\resource-leased\daemon.log", "$env:LOCALAPPDATA\resource-leased\daemon.log" -ErrorAction SilentlyContinue
    Invoke-Checked $rlease version
}

# The lease belongs to this PowerShell process.
function Test-Lease($rlease) {
    $token = Invoke-Checked $rlease acquire gpu0
    $status = Invoke-Checked $rlease status --json | ConvertFrom-Json
    $owner = ($status.resources | Where-Object name -eq 'gpu0').lease.pid
    if ($owner -ne $PID) { throw "lease owned by $owner, not $PID" }
    Invoke-Checked $rlease release gpu0 --token $token
}

$built = "$PWD\bin\resource-leased.exe"

Invoke-Checked $built install
$user = "$env:LOCALAPPDATA\Programs\resource-leased\rlease.exe"
Wait-Daemon $user
Test-Lease $user
Invoke-Checked $user reload
Invoke-Checked $built install   # upgrade over the running daemon
Wait-Daemon $user
Invoke-Checked $built uninstall

# The system daemon has its own config under ProgramData.
Invoke-Checked $built install --system
$system = "$env:ProgramFiles\resource-leased\rlease.exe"
Wait-Daemon $system
Test-Lease $system
Invoke-Checked $built install --system   # upgrade over the running service
Wait-Daemon $system
python -c "import sys; sys.path.insert(0, 'clients/python/src'); import rlease; print(rlease.resources())"
if ($LASTEXITCODE -ne 0) { throw 'Python client failed' }
Invoke-Checked $built uninstall --system

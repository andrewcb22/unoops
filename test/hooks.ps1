# Drives the PowerShell hook in a throwaway folder.
# Usage: test/hooks.ps1 <path to unoops>
param([Parameter(Mandatory)][string]$Exe)
$ErrorActionPreference = 'Stop'
$Exe = (Resolve-Path $Exe).Path
$tmp = Join-Path ([IO.Path]::GetTempPath()) ('unoops-' + [Guid]::NewGuid())
$env:UNOOPS_HOME = Join-Path $tmp 'data'
$proj = Join-Path $tmp 'my project'
New-Item -ItemType Directory -Force (Join-Path $proj 'docs') | Out-Null
$file = Join-Path $proj 'docs/a.txt'
Set-Content $file 'hello'
$start = Get-Location
Set-Location $proj

$global:typed = ''
function global:PSConsoleHostReadLine { $global:typed }
Invoke-Expression (& $Exe init powershell | Out-String)

function Invoke-Typed([string]$line) {
  $global:typed = $line
  $got = PSConsoleHostReadLine
  if ($got -ne $line) { throw "the command line was changed: $got" }
  Invoke-Expression $got
  $null = prompt
}
function Assert([bool]$ok, [string]$what) {
  if (-not $ok) { throw "FAILED: $what" }
  "ok: $what"
}

try {
  $global:LASTEXITCODE = 7
  Invoke-Typed 'Remove-Item -Recurse docs; "a ""quoted"" word" | Out-Null'
  Assert ($global:LASTEXITCODE -eq 7) 'exit code is preserved'
  Assert (-not (Test-Path docs)) 'folder deleted'
  & $Exe -y
  Assert ((Get-Content $file) -eq 'hello') 'folder restored'
  Invoke-Typed 'Set-Content docs/a.txt changed'
  & $Exe -y
  Assert ((Get-Content $file) -eq 'hello') 'overwrite reverted'
  & $Exe redo -y
  Assert ((Get-Content $file) -eq 'changed') 'redo'
} finally {
  Set-Location $start
  Remove-Item -Recurse -Force $tmp
}

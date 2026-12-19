# unoops: snapshots the folder around each command. Add to $PROFILE:
#   Invoke-Expression (& unoops init powershell | Out-String)
if (-not $global:__unoops_on) {
  if (-not (Test-Path Function:\PSConsoleHostReadLine)) {
    Write-Warning 'unoops: PSReadLine is not loaded; protection is off in this shell'
  } else {
    $global:__unoops_on = $true
    $global:__unoops_op = $null
    $global:__unoops_readline = $function:PSConsoleHostReadLine
    $global:__unoops_prompt = $function:prompt

    function global:__unoops_before([string]$line) {
      $code = $global:LASTEXITCODE
      $global:__unoops_op = $null
      if ($line.Trim() -and $PWD.Provider.Name -eq 'FileSystem') {
        try {
          $env:UNOOPS_CMD = $line
          $env:UNOOPS_CWD = $PWD.ProviderPath
          $global:__unoops_op = & __UNOOPS__ hook-before
        } catch { } finally {
          Remove-Item Env:\UNOOPS_CMD, Env:\UNOOPS_CWD -ErrorAction Ignore
        }
      }
      $global:LASTEXITCODE = $code
    }
    function global:__unoops_after {
      if ($global:__unoops_op) {
        $code = $global:LASTEXITCODE
        try { & __UNOOPS__ hook-after $global:__unoops_op } catch { }
        $global:__unoops_op = $null
        $global:LASTEXITCODE = $code
      }
    }
    function global:PSConsoleHostReadLine {
      $line = & $global:__unoops_readline
      __unoops_before $line
      $line
    }
    function global:prompt {
      # The original prompt goes first, so that it still sees the real $?.
      & $global:__unoops_prompt
      __unoops_after
    }
  }
}

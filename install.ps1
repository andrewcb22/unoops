# Installs the latest unoops on Windows, for the current user only:
#   irm https://raw.githubusercontent.com/andrewcb22/unoops/main/install.ps1 | iex
#
# UNOOPS_INSTALL_DIR  where to put it (default: %LOCALAPPDATA%\Programs\unoops)
# UNOOPS_BASE_URL     where to download from (default: the latest GitHub release)
# UNOOPS_NO_PATH      set to leave PATH alone
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

  $base = if ($env:UNOOPS_BASE_URL) { $env:UNOOPS_BASE_URL } else { 'https://github.com/andrewcb22/unoops/releases/latest/download' }
  $dir = if ($env:UNOOPS_INSTALL_DIR) { $env:UNOOPS_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\unoops' }

  # A 32-bit PowerShell reports the real processor in the second variable.
  $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  $arch = switch ($cpu) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "unoops: unsupported processor $cpu" }
  }
  $name = "unoops_windows_$arch.zip"

  $tmp = Join-Path ([IO.Path]::GetTempPath()) ('unoops-' + [Guid]::NewGuid())
  New-Item -ItemType Directory $tmp | Out-Null
  try {
    Write-Host "Downloading $name"
    $zip = Join-Path $tmp $name
    $sums = Join-Path $tmp 'checksums.txt'
    Invoke-WebRequest -UseBasicParsing "$base/$name" -OutFile $zip
    Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile $sums

    $want = Get-Content $sums | ForEach-Object { , ($_ -split '\s+') } | Where-Object { $_[1] -eq $name } | ForEach-Object { $_[0] }
    if (-not $want) { throw "unoops: $name is not listed in checksums.txt" }
    $sha = [Security.Cryptography.SHA256]::Create()
    $got = [BitConverter]::ToString($sha.ComputeHash([IO.File]::ReadAllBytes($zip))) -replace '-', ''
    if ($got -ne $want) { throw 'unoops: checksum mismatch, nothing was installed' }

    Expand-Archive $zip (Join-Path $tmp 'x')
    New-Item -ItemType Directory -Force $dir | Out-Null
    $exe = Join-Path $dir 'unoops.exe'
    Copy-Item (Join-Path $tmp 'x\unoops.exe') $exe -Force
    & $exe version
  } finally {
    Remove-Item -Recurse -Force $tmp
  }

  if (-not $env:UNOOPS_NO_PATH) {
    # Through the registry, so that entries such as %USERPROFILE% stay as they are.
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    try {
      $old = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
      if (($old -split ';') -notcontains $dir) {
        $new = (@($old.TrimEnd(';'), $dir) | Where-Object { $_ }) -join ';'
        $key.SetValue('Path', $new, 'ExpandString')
        # Any change made this way tells running programs to reload the environment.
        [Environment]::SetEnvironmentVariable('UNOOPS_INSTALLER', $null, 'User')
      }
    } finally {
      $key.Close()
    }
    if (($env:Path -split ';') -notcontains $dir) { $env:Path += ";$dir" }
  }

  Write-Host ''
  Write-Host "Installed in $dir. To turn it on in every PowerShell window, run this once:"
  Write-Host ''
  Write-Host "  if (-not (Test-Path `$PROFILE)) { New-Item -Force `$PROFILE | Out-Null }"
  Write-Host "  Add-Content `$PROFILE 'Invoke-Expression (& unoops init powershell | Out-String)'"
  Write-Host ''
  Write-Host 'Then open a new window. If Windows says scripts are disabled, see the README.'
}

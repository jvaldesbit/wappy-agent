# Instala el cliente wappy en Windows: descarga el último release (verifica SHA-256), empareja y crea una
# tarea programada que arranca al iniciar sesión y se reinicia sola.
#
#   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/jvaldesbit/wappy-agent/main/install.ps1))) `
#       -Server https://TU-CENTRAL -Code CODIGO -Name MI-PC
param([Parameter(Mandatory)][string]$Server, [Parameter(Mandatory)][string]$Code, [string]$Name = $env:COMPUTERNAME)
$ErrorActionPreference = 'Stop'
if ($Server -notmatch '^https://') { throw 'la central debe ser https://' }
$repo = 'jvaldesbit/wappy-agent'; $asset = 'wappy-windows-amd64.exe'
$base = "https://github.com/$repo/releases/latest/download"
$dir = Join-Path $env:LOCALAPPDATA 'wappy'; New-Item -ItemType Directory -Force $dir | Out-Null
$exe = Join-Path $dir 'wappy.exe'; $tmp = Join-Path $dir 'wappy.exe.new'

Write-Host "→ descargando $asset"
Invoke-WebRequest "$base/$asset" -OutFile $tmp
$sums = (Invoke-WebRequest "$base/SHA256SUMS").Content -split "`n"
$want = ($sums | Where-Object { $_ -match " $([regex]::Escape($asset))\s*$" } | Select-Object -First 1) -split '\s+' | Select-Object -First 1
$got = (Get-FileHash $tmp -Algorithm SHA256).Hash.ToLower()
if (-not $want -or $want.ToLower() -ne $got) { Remove-Item $tmp -Force; throw 'el SHA-256 no coincide; abortando' }
Write-Host '✓ SHA-256 verificado'

Stop-ScheduledTask -TaskName 'wappy-agent' -ErrorAction SilentlyContinue
Move-Item -Force $tmp $exe
& $exe agent --server $Server --pair $Code --name $Name
if ($LASTEXITCODE -ne 0) { throw 'emparejamiento fallido' }

$a = New-ScheduledTaskAction -Execute $exe -Argument 'agent'
$t = New-ScheduledTaskTrigger -AtLogOn
$s = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName 'wappy-agent' -Action $a -Trigger $t -Settings $s -Force | Out-Null
Start-ScheduledTask -TaskName 'wappy-agent'
Write-Host '✓ wappy-agent instalado y en marcha.'
if (-not (Get-Command orca -ErrorAction SilentlyContinue)) { Write-Warning "'orca' no está en el PATH de Windows: el cliente lo necesita." }

# Usage: .\install.ps1 -Binary .\classload.exe -Sha256 <hash> [-Dest "$env:LOCALAPPDATA\classload"]
param([Parameter(Mandatory)][string]$Binary,[Parameter(Mandatory)][string]$Sha256,[string]$Dest="$env:LOCALAPPDATA\classload")
$got=(Get-FileHash -Algorithm SHA256 $Binary).Hash.ToLower()
if($got -ne $Sha256.ToLower()){ throw "sha256 mismatch" }
New-Item -ItemType Directory -Force $Dest | Out-Null
Copy-Item $Binary (Join-Path $Dest "classload.exe") -Force
Write-Host "installed to $Dest\classload.exe"

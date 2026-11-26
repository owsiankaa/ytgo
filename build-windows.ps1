# Instaluje wymagane narzedzia (Go) i buduje YTMusicDL.exe na Windows.
# Uruchamiaj przez install-and-build.bat (dwuklik).
param([switch]$Shortcut)
$ErrorActionPreference = "Stop"
Set-Location -LiteralPath $PSScriptRoot

function Refresh-Path {
    $m = [Environment]::GetEnvironmentVariable("Path", "Machine")
    $u = [Environment]::GetEnvironmentVariable("Path", "User")
    $env:Path = "$m;$u;$env:ProgramFiles\Go\bin"
}
function Has-Go { Refresh-Path; return [bool](Get-Command go -ErrorAction SilentlyContinue) }

Write-Host "== YT Music DL: instalacja i budowanie ==" -ForegroundColor Cyan

# 1) Go
if (Has-Go) {
    Write-Host "[1/3] Go jest juz zainstalowane: $(go version)" -ForegroundColor Green
} else {
    Write-Host "[1/3] Instaluje Go..." -ForegroundColor Yellow
    $done = $false
    if (Get-Command winget -ErrorAction SilentlyContinue) {
        try {
            winget install -e --id GoLang.Go --silent --accept-package-agreements --accept-source-agreements
            $done = Has-Go
        } catch { Write-Host "winget nie zadzialal, probuje pobrac instalator recznie." }
    }
    if (-not $done) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
        $rel = (Invoke-RestMethod "https://go.dev/dl/?mode=json")[0]
        $f = $rel.files | Where-Object { $_.os -eq "windows" -and $_.arch -eq "amd64" -and $_.kind -eq "installer" } | Select-Object -First 1
        $msi = Join-Path $env:TEMP $f.filename
        Write-Host "Pobieram $($f.filename)..."
        Invoke-WebRequest "https://go.dev/dl/$($f.filename)" -OutFile $msi
        Write-Host "Instaluje (Windows moze zapytac o zgode administratora)..."
        Start-Process msiexec.exe -ArgumentList "/i `"$msi`" /qn" -Verb RunAs -Wait
        Remove-Item $msi -ErrorAction SilentlyContinue
    }
    if (-not (Has-Go)) { throw "Nie udalo sie zainstalowac Go. Zainstaluj recznie z https://go.dev/dl/ i uruchom skrypt ponownie." }
    Write-Host "Zainstalowano: $(go version)" -ForegroundColor Green
}

# 2) Budowanie
Write-Host "[2/3] Buduje YTMusicDL.exe..." -ForegroundColor Yellow
if (Test-Path dist) { Remove-Item dist -Recurse -Force }
New-Item -ItemType Directory -Path dist | Out-Null
$env:CGO_ENABLED = "0"; $env:GOOS = "windows"; $env:GOARCH = "amd64"
go build -trimpath -ldflags "-s -w -H=windowsgui" -o "dist\YTMusicDL.exe" .
if ($LASTEXITCODE -ne 0) { throw "Budowanie nie powiodlo sie." }

# 3) Skrot na pulpicie (opcjonalnie)
Write-Host "[3/3] Gotowe: $PSScriptRoot\dist\YTMusicDL.exe" -ForegroundColor Green
if (-not $Shortcut) {
    $a = Read-Host "Utworzyc skrot na pulpicie? (t/n)"
    $Shortcut = $a -match '^[tTyY]'
}
if ($Shortcut) {
    $lnk = Join-Path ([Environment]::GetFolderPath("Desktop")) "YT Music DL.lnk"
    $s = (New-Object -ComObject WScript.Shell).CreateShortcut($lnk)
    $s.TargetPath = Join-Path $PSScriptRoot "dist\YTMusicDL.exe"
    $s.WorkingDirectory = Join-Path $PSScriptRoot "dist"
    $s.Save()
    Write-Host "Skrot utworzony na pulpicie." -ForegroundColor Green
}
Write-Host ""
Write-Host "Przy pierwszym uruchomieniu program sam pobierze yt-dlp, ffmpeg i deno (potrzebny internet)." -ForegroundColor Cyan

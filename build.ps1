$ErrorActionPreference = "Stop"
$Go = "C:\Program Files\Go\bin\go.exe"
$env:CGO_ENABLED = "0"
$env:GOMAXPROCS = "2"

New-Item -ItemType Directory -Force -Path ".\dist" | Out-Null

$targets = @(
    @{ OS = "windows"; ARCH = "amd64"; EXT = ".exe"; EXTRA = @{} },
    @{ OS = "linux";   ARCH = "amd64"; EXT = "";     EXTRA = @{} },
    @{ OS = "linux";   ARCH = "arm64"; EXT = "";     EXTRA = @{} },
    @{ OS = "linux";   ARCH = "arm";   EXT = "";     EXTRA = @{ GOARM = "7" } },
    @{ OS = "linux";   ARCH = "mipsle"; EXT = "";    EXTRA = @{ GOMIPS = "softfloat" } }
)

foreach ($t in $targets) {
    $env:GOOS = $t.OS
    $env:GOARCH = $t.ARCH
    Remove-Item Env:GOARM -ErrorAction SilentlyContinue
    Remove-Item Env:GOMIPS -ErrorAction SilentlyContinue
    foreach ($k in $t.EXTRA.Keys) {
        Set-Item -Path "Env:$k" -Value $t.EXTRA[$k]
    }
    $out = ".\dist\jsyd-iptv-$($t.OS)-$($t.ARCH)$($t.EXT)"
    Write-Host "Building $out ..."
    & $Go build -p 2 -trimpath -ldflags="-s -w" -o $out .
}

Get-ChildItem .\dist | Format-Table Name, @{Label="Size(MB)";Expression={[math]::Round($_.Length/1MB, 2)}} -AutoSize

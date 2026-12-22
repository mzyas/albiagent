#Requires -Version 7
<#
.SYNOPSIS
Builds the Windows packages of the desktop shell into desktop-dist/ in the repository root: for amd64 and arm64, a zip
and an installer.

.DESCRIPTION
Needs the built panel (`pnpm build` in the repository root), Go, and NSIS for the installers. The release workflow
and CI run this same script; see AGENTS.md beside it for why it does what it does.

.PARAMETER Version
A version such as 1.2.0 or v1.2.0-rc.1. The program carries all of it; the file properties and the installer can only
hold the numbers.

.PARAMETER SkipInstaller
Builds the zips only, for a machine without NSIS.
#>
param(
    [string] $Version = "0.0.0-dev",
    [switch] $SkipInstaller
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"

$Version = $Version -creplace "^v", ""
if ($Version -notmatch "^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$") {
    throw "Not a version: '$Version'. Expected SemVer without '+' build metadata, e.g. 1.2.0 or 1.2.0-rc.1."
}
$numericVersion = $Version -replace "-.*$", ""
foreach ($part in $numericVersion.Split(".")) {
    if ($part.Length -gt 5 -or [int]$part -gt 65535) {
        throw "Version component '$part' in '$Version' exceeds the Windows 16-bit limit (65535)."
    }
}

# Wails only prints a warning when makensis is missing, after the slow part, and still exits with 0.
$nsisToPrepend = $null
if (-not $SkipInstaller -and -not (Get-Command makensis -ErrorAction Ignore)) {
    # The NSIS setup does not put itself on PATH.
    $nsisCandidates = @(${env:ProgramFiles(x86)}, $env:ProgramFiles) | Where-Object { $_ } | ForEach-Object { Join-Path $_ "NSIS" }
    $nsisToPrepend = $nsisCandidates | Where-Object { Test-Path (Join-Path $_ "makensis.exe") } | Select-Object -First 1
    if (-not $nsisToPrepend) {
        throw "makensis not found. Install NSIS (https://nsis.sourceforge.io), or pass -SkipInstaller."
    }
}

$repo = (Resolve-Path (Join-Path $PSScriptRoot "../..")).Path
$outDir = Join-Path $repo "desktop-dist"
$panel = Join-Path $repo "packages/panel/dist/index.html"
if (-not (Test-Path $panel) -or (Get-Item $panel).Length -eq 0) {
    throw "The panel is not built: $panel is missing or empty. Run 'pnpm build' in the repository root first."
}

$name = "albiagent-desktop"
$bin = Join-Path $PSScriptRoot "build/bin"
$projectFile = Join-Path $PSScriptRoot "wails.json"
$project = [IO.File]::ReadAllText($projectFile)
if ($project -notmatch '"productVersion":\s*"[^"]*"') {
    throw "wails.json has no info.productVersion to set."
}

# Wails writes these once and then keeps them, so they would not follow a new appicon.png or a Wails upgrade.
foreach ($stale in "build/bin", "build/windows/icon.ico", "build/windows/wails.exe.manifest") {
    Remove-Item (Join-Path $PSScriptRoot $stale) -Recurse -Force -ErrorAction Ignore
}
# Clean stale files from frontend/ (everything except .gitkeep) so //go:embed all:frontend embeds only index.html.
Get-ChildItem (Join-Path $PSScriptRoot "frontend") -Force |
    Where-Object { $_.Name -ne ".gitkeep" } |
    Remove-Item -Recurse -Force

# Isolate Go build env (and any temporary PATH addition) so ambient GOOS/GOARCH/CGO_ENABLED do not break `go run` or leak CGO.
$savedEnv = @{
    GOOS        = $env:GOOS
    GOARCH      = $env:GOARCH
    CGO_ENABLED = $env:CGO_ENABLED
    PATH        = $env:PATH
}

Push-Location $PSScriptRoot
try {
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction Ignore
    $env:CGO_ENABLED = "0"
    if ($nsisToPrepend) {
        $env:PATH = "$nsisToPrepend;$env:PATH"
    }

    Copy-Item $panel "frontend/index.html" -Force

    # Wails takes the version for the file properties and the installer from wails.json and nowhere else.
    $versioned = $project -replace '("productVersion":\s*")[^"]*"', "`${1}$numericVersion`""
    [IO.File]::WriteAllText($projectFile, $versioned)

    # The command line tool has to match the library, so its version comes from go.mod too.
    $wails = go list -m -f "{{.Version}}" github.com/wailsapp/wails/v2
    if ($LASTEXITCODE -ne 0) { throw "Could not read the Wails version from go.mod." }

    $buildArgs = @(
        "build", "-trimpath", "-skipbindings", "-m", "-nosyncgomod"
        "-platform", "windows/amd64,windows/arm64"
        "-ldflags", "-s -w -X main.version=$Version"
    )
    if (-not $SkipInstaller) { $buildArgs += "-nsis", "-installscope", "user" }
    go run "github.com/wailsapp/wails/v2/cmd/wails@$wails" @buildArgs
    if ($LASTEXITCODE -ne 0) { throw "wails build failed." }
} finally {
    foreach ($entry in $savedEnv.GetEnumerator()) {
        if ($null -eq $entry.Value) {
            Remove-Item "Env:$($entry.Key)" -ErrorAction Ignore
        } else {
            Set-Item "Env:$($entry.Key)" $entry.Value
        }
    }
    [IO.File]::WriteAllText($projectFile, $project)
    Pop-Location
}

if (Test-Path $outDir) {
    Remove-Item $outDir -Recurse -Force
}
New-Item $outDir -ItemType Directory | Out-Null

foreach ($arch in "amd64", "arm64") {
    $package = Join-Path $outDir "${name}_${Version}_windows_${arch}"

    # WebView2 names its data folder after the .exe, so the program keeps one name in every package and every version.
    # Otherwise an upgrade would lose what the panel keeps in localStorage.
    $staging = Join-Path $bin "zip-$arch"
    New-Item $staging -ItemType Directory | Out-Null
    Copy-Item (Join-Path $bin "$name-$arch.exe") (Join-Path $staging "$name.exe")
    Copy-Item (Join-Path $repo "LICENSE") $staging
    Compress-Archive (Join-Path $staging "*") "$package.zip"

    if (-not $SkipInstaller) {
        Move-Item (Join-Path $bin "$name-$arch-installer.exe") "${package}_setup.exe"
    }
}

Get-ChildItem $outDir | Format-Table Name, @{ Name = "MB"; Expression = { [math]::Round($_.Length / 1MB, 1) } }

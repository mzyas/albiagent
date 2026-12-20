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

$Version = $Version -replace "^v", ""
if ($Version -notmatch "^\d+\.\d+\.\d+([-+][0-9A-Za-z.+-]+)?$") {
    throw "Not a version: '$Version'. Expected something like 1.2.0 or 1.2.0-rc.1."
}
$numericVersion = $Version -replace "[-+].*$", ""

# Wails only prints a warning when makensis is missing, after the slow part, and still exits with 0.
if (-not $SkipInstaller -and -not (Get-Command makensis -ErrorAction Ignore)) {
    # The NSIS setup does not put itself on PATH.
    $nsis = Join-Path ${env:ProgramFiles(x86)} "NSIS"
    if (-not (Test-Path (Join-Path $nsis "makensis.exe"))) {
        throw "makensis not found. Install NSIS (https://nsis.sourceforge.io), or pass -SkipInstaller."
    }
    $env:PATH = "$nsis;$env:PATH"
}

$repo = (Resolve-Path (Join-Path $PSScriptRoot "../..")).Path
$outDir = Join-Path $repo "desktop-dist"
$panel = Join-Path $repo "packages/panel/dist/index.html"
if (-not (Test-Path $panel)) {
    throw "The panel is not built: $panel is missing. Run 'pnpm build' in the repository root first."
}

$name = "albiagent-desktop"
$bin = Join-Path $PSScriptRoot "build/bin"
$projectFile = Join-Path $PSScriptRoot "wails.json"
$project = [IO.File]::ReadAllText($projectFile)

# Wails writes these two once and then keeps them, so they would not follow a new appicon.png or a Wails upgrade.
foreach ($stale in "build/bin", "build/windows/icon.ico", "build/windows/wails.exe.manifest") {
    Remove-Item (Join-Path $PSScriptRoot $stale) -Recurse -Force -ErrorAction Ignore
}

Push-Location $PSScriptRoot
try {
    Copy-Item $panel "frontend/index.html" -Force

    # Wails takes the version for the file properties and the installer from wails.json and nowhere else.
    $versioned = $project -replace '("productVersion":\s*")[^"]*"', "`${1}$numericVersion`""
    if ($versioned -notmatch [regex]::Escape("`"$numericVersion`"")) {
        throw "wails.json has no info.productVersion to set."
    }
    [IO.File]::WriteAllText($projectFile, $versioned)

    # The command line tool has to match the library, so its version comes from go.mod too.
    $wails = go list -m -f "{{.Version}}" github.com/wailsapp/wails/v2
    if ($LASTEXITCODE -ne 0) { throw "Could not read the Wails version from go.mod." }

    $buildArgs = @(
        "build", "-trimpath"
        "-platform", "windows/amd64,windows/arm64"
        "-ldflags", "-s -w -X main.version=$Version"
    )
    if (-not $SkipInstaller) { $buildArgs += "-nsis", "-installscope", "user" }
    go run "github.com/wailsapp/wails/v2/cmd/wails@$wails" @buildArgs
    if ($LASTEXITCODE -ne 0) { throw "wails build failed." }
} finally {
    [IO.File]::WriteAllText($projectFile, $project)
    Pop-Location
}

Remove-Item $outDir -Recurse -Force -ErrorAction Ignore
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

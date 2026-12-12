#Requires -Version 5.1
param(
    [string]$OutputDir = "",
    [ValidateSet("Auto", "Docker", "Native")][string]$Mode = "Auto",
    [string]$PgContainer, [string]$NocobaseVolume,
    [string]$PgHost, [int]$PgPort,
    [string]$DbUser, [string]$DbName, [switch]$Compress
)
$ErrorActionPreference = "Stop"
$cli = @("backup", "--mode", $Mode)
foreach ($key in "OutputDir","PgContainer","NocobaseVolume","PgHost","PgPort","DbUser","DbName") {
    if ($PSBoundParameters[$key]) { $cli += @("--$key", $PSBoundParameters[$key]) }
}
if ($Compress) { $cli += "--compress" }
& node (Join-Path $PSScriptRoot "snapshot.mjs") @cli
exit $LASTEXITCODE

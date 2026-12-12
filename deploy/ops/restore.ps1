#Requires -Version 5.1
param(
    [Parameter(Mandatory = $true)][string]$SnapshotDir,
    [ValidateSet("Auto", "Docker", "Native")][string]$Mode = "Auto",
    [string]$PgContainer, [string]$NocobaseVolume,
    [string]$PgHost, [int]$PgPort,
    [string]$DbUser, [string]$DbName,
    # Compatibility only. The new restore never kills a process by its name.
    [switch]$SkipStopLocalGateway, [switch]$RecoverEnv, [switch]$VerifyOnly
)
$ErrorActionPreference = "Stop"
$cli = @("restore", $SnapshotDir, "--mode", $Mode)
foreach ($key in "PgContainer","NocobaseVolume","PgHost","PgPort","DbUser","DbName") {
    if ($PSBoundParameters[$key]) { $cli += @("--$key", $PSBoundParameters[$key]) }
}
if ($RecoverEnv) { $cli += "--recover-env" }
if ($VerifyOnly) { $cli += "--verify-only" }
& node (Join-Path $PSScriptRoot "snapshot.mjs") @cli
exit $LASTEXITCODE

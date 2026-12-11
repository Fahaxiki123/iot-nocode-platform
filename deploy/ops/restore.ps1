# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V1.2 Section 6.2 & Phase 2)
# Windows 异机恢复演练脚本 (PowerShell 5.1+)
# ==============================================================================
param(
    [Parameter(Mandatory = $true)]
    [string]$SnapshotDir,
    [string]$PgContainer = "iot-postgres-db",
    [string]$DbUser = "iot_admin",
    [string]$DbName = "iot_platform"
)

$ErrorActionPreference = "Stop"
$ProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)

if (-not (Test-Path $SnapshotDir)) {
    throw "Snapshot directory not found: $SnapshotDir"
}

Write-Host "[RESTORE] Verifying SHA-256 manifest in $SnapshotDir..."
$ManifestPath = Join-Path $SnapshotDir "MANIFEST_SHA256.txt"
if (Test-Path $ManifestPath) {
    Get-Content $ManifestPath | ForEach-Object {
        if ($_ -match "^([0-9A-Fa-f]{64})\s+(.+)$") {
            $expected = $Matches[1].ToUpperInvariant()
            $rel = $Matches[2]
            $target = Join-Path $SnapshotDir $rel
            $actual = (Get-FileHash -Algorithm SHA256 $target).Hash.ToUpperInvariant()
            if ($expected -ne $actual) {
                throw "SHA-256 mismatch on $rel (expected $expected, got $actual)"
            }
        }
    }
    Write-Host "[RESTORE] SHA-256 integrity check PASSED."
}

# 1. 恢复网关 WAL 缓冲
$WalSnap = Join-Path $SnapshotDir "gateway_wal"
if (Test-Path $WalSnap) {
    $WalDst = Join-Path $ProjectRoot "data\gateway"
    New-Item -ItemType Directory -Force -Path $WalDst | Out-Null
    Copy-Item -Recurse -Force "$WalSnap\*" $WalDst
    Write-Host "[RESTORE] Restored gateway WAL buffer to $WalDst"
}

# 2. 恢复 PostgreSQL 16 主库
$DumpFile = Join-Path $SnapshotDir "postgres_${DbName}.sql"
$DockerCmd = Get-Command docker -ErrorAction SilentlyContinue
if ((Test-Path $DumpFile) -and ($null -ne $DockerCmd)) {
    $Running = docker ps --filter "name=$PgContainer" --format "{{.Names}}" 2>$null
    if ($Running -match $PgContainer) {
        Write-Host "[RESTORE] Restoring SQL dump into $PgContainer/$DbName..."
        Get-Content -Raw -Encoding utf8 $DumpFile | docker exec -i $PgContainer psql -U $DbUser -d $DbName -v ON_ERROR_STOP=1
        Write-Host "[RESTORE] PostgreSQL restore complete. Restarting iot-gateway & nocobase-app to reload schema..."
        docker restart iot-gateway iot-nocobase-app | Out-Null
    } else {
        Write-Warning "[RESTORE] Container '$PgContainer' is not running. Start 'docker compose up -d postgres-db' first, then re-run."
    }
} else {
    Write-Host "[RESTORE] Manifest & WAL verification complete (no active Docker DB dump restore requested)."
}

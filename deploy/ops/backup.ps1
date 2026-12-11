# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V1.2 Section 6.2 & Phase 2)
# Windows 本地调试 -> 云端迁移 / 异机备份快照脚本 (PowerShell 5.1+)
# 备份范围：PostgreSQL 统一主库全量转储 + 编排配置 + NocoBase 元数据 + Go 网关 WAL 缓冲
# ==============================================================================
param(
    [string]$OutputDir = "",
    [string]$PgContainer = "iot-postgres-db",
    [string]$DbUser = "iot_admin",
    [string]$DbName = "iot_platform"
)

$ErrorActionPreference = "Stop"
$ProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$Timestamp = Get-Date -Format "yyyyMMdd_HHmmss"

if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    $OutputDir = Join-Path $ProjectRoot "backups\snapshot_$Timestamp"
}

New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
Write-Host "[BACKUP] Creating V1.2 cross-machine snapshot in: $OutputDir"

# 1. 导出编排与环境配置（供异机一键还原）
foreach ($rel in @("docker-compose.yml", ".env.example", ".env")) {
    $src = Join-Path $ProjectRoot $rel
    if (Test-Path $src) {
        Copy-Item -Force $src (Join-Path $OutputDir $rel)
    }
}

foreach ($dirRel in @("nocobase", "deploy\nginx", "deploy\caddy", "deploy\security")) {
    $srcDir = Join-Path $ProjectRoot $dirRel
    if (Test-Path $srcDir) {
        $dstDir = Join-Path $OutputDir $dirRel
        New-Item -ItemType Directory -Force -Path $dstDir | Out-Null
        Copy-Item -Recurse -Force "$srcDir\*" $dstDir
    }
}

# 2. 备份 Go 协议网关本地 WAL 断库补写缓冲文件
$WalDir = Join-Path $ProjectRoot "data\gateway"
if (Test-Path $WalDir) {
    $WalOut = Join-Path $OutputDir "gateway_wal"
    New-Item -ItemType Directory -Force -Path $WalOut | Out-Null
    Copy-Item -Recurse -Force "$WalDir\*" $WalOut
    Write-Host "[BACKUP] Captured gateway WAL buffer directory."
}

# 3. 备份 PostgreSQL 16 统一主库（若 Docker 容器正在运行则执行在线一致性 pg_dump）
$DumpFile = Join-Path $OutputDir "postgres_${DbName}.sql"
$DockerCmd = Get-Command docker -ErrorAction SilentlyContinue
if ($null -ne $DockerCmd) {
    $Running = docker ps --filter "name=$PgContainer" --format "{{.Names}}" 2>$null
    if ($Running -match $PgContainer) {
        Write-Host "[BACKUP] Running pg_dump from active container $PgContainer..."
        docker exec $PgContainer pg_dump -U $DbUser -d $DbName --clean --if-exists --no-owner | Out-File -FilePath $DumpFile -Encoding utf8
        Write-Host "[BACKUP] Database dump saved: $DumpFile"
    } else {
        Write-Warning "[BACKUP] Container '$PgContainer' is not running; copying db/init SQL seed definitions instead."
        $InitOut = Join-Path $OutputDir "db_init_fallback"
        New-Item -ItemType Directory -Force -Path $InitOut | Out-Null
        if (Test-Path (Join-Path $ProjectRoot "db\init")) {
            Copy-Item -Recurse -Force (Join-Path $ProjectRoot "db\init\*") $InitOut
        }
    }
} else {
    Write-Warning "[BACKUP] Docker CLI not installed on this host; packaging configuration & WAL snapshot for offline verification."
}

# 4. 生成 SHA-256 校验清单
$ManifestPath = Join-Path $OutputDir "MANIFEST_SHA256.txt"
Get-ChildItem -Recurse -File $OutputDir | Where-Object { $_.Name -ne "MANIFEST_SHA256.txt" } | ForEach-Object {
    $hash = (Get-FileHash -Algorithm SHA256 $_.FullName).Hash
    $relPath = $_.FullName.Substring($OutputDir.Length + 1)
    "$hash  $relPath"
} | Out-File -FilePath $ManifestPath -Encoding utf8

Write-Host "[BACKUP] Snapshot complete. Manifest: $ManifestPath"

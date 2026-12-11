# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0 Hardened — #18 & Addendum Fixed)
# Windows 全量一致性快照备份脚本 (PowerShell 5.1+)
#
# 修复与保障：
#   1. 自动读取项目 .env 配置，所有文本清单强制使用无 BOM UTF-8 编码写入。
#   2. 同时支持 Docker 容器模式 (iot-postgres-db + nocobase_storage 卷) 与原生 PostgreSQL 16 模式 (D:\Tools\pgsql16 :15432)。
#   3. 彻底移除 db_init_fallback 假成功兜底：任何 pg_dump / 卷导出失败或数据库未运行立即返回非零退出码 (exit 1)！
#   4. 完整归档：PG16 全库 SQL + nocobase_storage + 编排配置 + WAL 缓冲 (wal_buffer.jsonl & wal_quarantine.jsonl) + SHA-256 清单。
# ==============================================================================
param(
    [string]$OutputDir = "",
    [ValidateSet("Auto", "Docker", "Native")]
    [string]$Mode = "Auto",
    [string]$PgContainer = "iot-postgres-db",
    [string]$NocobaseVolume = "iot_platform_nocobase_storage",
    [string]$PgHost = "127.0.0.1",
    [int]$PgPort = 15432,
    [string]$DbUser = "",
    [string]$DbName = ""
)

$ErrorActionPreference = "Stop"
$Utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$ProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)

# 1. 自动加载 .env 环境变量
$EnvMap = @{}
$EnvFile = Join-Path $ProjectRoot ".env"
if (Test-Path $EnvFile) {
    foreach ($line in [System.IO.File]::ReadAllLines($EnvFile)) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) { continue }
        $eq = $trimmed.IndexOf("=")
        if ($eq -gt 0) {
            $k = $trimmed.Substring(0, $eq).Trim()
            $v = $trimmed.Substring($eq + 1).Trim().Trim('"').Trim("'")
            $EnvMap[$k] = $v
        }
    }
}

if ([string]::IsNullOrWhiteSpace($DbName)) {
    $DbName = if ($EnvMap.ContainsKey("POSTGRES_DB")) { $EnvMap["POSTGRES_DB"] } else { "iot_platform" }
}
if ([string]::IsNullOrWhiteSpace($DbUser)) {
    $DbUser = if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER")) { $EnvMap["POSTGRES_SUPERUSER"] } elseif ($EnvMap.ContainsKey("POSTGRES_USER")) { $EnvMap["POSTGRES_USER"] } else { "postgres" }
}

$Timestamp = Get-Date -Format "yyyyMMdd_HHmmss"
if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    $OutputDir = Join-Path $ProjectRoot "backups\snapshot_$Timestamp"
}
New-Item -ItemType Directory -Force -Path $OutputDir | Out-Null
Write-Host "[BACKUP] Creating V2.0 verified snapshot in: $OutputDir"

# 2. 判定运行模式（Docker 容器 vs 原生 PostgreSQL 16）
$ResolvedMode = $Mode
$DockerCmd = Get-Command docker -ErrorAction SilentlyContinue
if ($ResolvedMode -eq "Auto") {
    $ContainerRunning = $false
    if ($null -ne $DockerCmd) {
        $names = & docker ps --filter "name=^/${PgContainer}$" --format "{{.Names}}" 2>$null
        if ($LASTEXITCODE -eq 0 -and ($names -contains $PgContainer)) {
            $ContainerRunning = $true
        }
    }
    if ($ContainerRunning) {
        $ResolvedMode = "Docker"
    } else {
        $ResolvedMode = "Native"
    }
}

# 3. 执行 PostgreSQL 16 在线一致性全量转储（严查退出码，绝不静默假成功！）
$DumpFile = Join-Path $OutputDir "postgres_${DbName}.sql"
if ($ResolvedMode -eq "Docker") {
    if ($null -eq $DockerCmd) {
        Write-Error "[BACKUP-FATAL] Docker CLI is not available."
        exit 1
    }
    $names = & docker ps --filter "name=^/${PgContainer}$" --format "{{.Names}}"
    if ($LASTEXITCODE -ne 0 -or -not ($names -contains $PgContainer)) {
        Write-Error "[BACKUP-FATAL] PostgreSQL container '$PgContainer' is not running. Refusing to create incomplete snapshot."
        exit 1
    }
    Write-Host "[BACKUP] Dumping PostgreSQL '$DbName' from container '$PgContainer' (preserving role ownership)..."
    & docker exec $PgContainer sh -c "pg_dump -U '$DbUser' -d '$DbName' --clean --if-exists > /tmp/iot_backup.sql"
    if ($LASTEXITCODE -ne 0) {
        Write-Error "[BACKUP-FATAL] docker exec pg_dump failed with exit code $LASTEXITCODE"
        exit 1
    }
    & docker cp "${PgContainer}:/tmp/iot_backup.sql" $DumpFile
    $cpExit = $LASTEXITCODE
    & docker exec $PgContainer rm -f /tmp/iot_backup.sql 2>$null
    if ($cpExit -ne 0) {
        Write-Error "[BACKUP-FATAL] docker cp of SQL dump failed with exit code $cpExit"
        exit 1
    }

    # 同步备份 nocobase_storage 持久化卷 (#18 修复)
    $VolArchive = Join-Path $OutputDir "nocobase_storage.tar"
    $VolCheck = & docker volume ls --filter "name=^${NocobaseVolume}$" --format "{{.Name}}"
    if ($LASTEXITCODE -eq 0 -and ($VolCheck -contains $NocobaseVolume)) {
        Write-Host "[BACKUP] Archiving Docker volume '$NocobaseVolume'..."
        & docker run --rm -v "${NocobaseVolume}:/vol:ro" -v "${OutputDir}:/backup" alpine:3.20 tar -cf /backup/nocobase_storage.tar -C /vol .
        if ($LASTEXITCODE -ne 0) {
            Write-Error "[BACKUP-FATAL] Failed to archive volume '$NocobaseVolume' (exit code $LASTEXITCODE)"
            exit 1
        }
    }
} else {
    # Native PostgreSQL 16 模式（自动定位 PATH 或 D:\Tools\pgsql16\bin\pg_dump.exe）
    $PgDumpExe = (Get-Command pg_dump.exe -ErrorAction SilentlyContinue).Source
    if (-not $PgDumpExe -and (Test-Path "D:\Tools\pgsql16\bin\pg_dump.exe")) {
        $PgDumpExe = "D:\Tools\pgsql16\bin\pg_dump.exe"
    }
    if (-not $PgDumpExe) {
        Write-Error "[BACKUP-FATAL] Neither running Docker container '$PgContainer' nor native pg_dump.exe found!"
        exit 1
    }
    if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER_PASSWORD") -and -not $env:PGPASSWORD) {
        $env:PGPASSWORD = $EnvMap["POSTGRES_SUPERUSER_PASSWORD"]
    }
    $env:PGCLIENTENCODING = "UTF8"
    Write-Host "[BACKUP] Dumping native PostgreSQL '$DbName' from ${PgHost}:${PgPort} as '$DbUser' (preserving role ownership)..."
    & $PgDumpExe -h $PgHost -p $PgPort -U $DbUser -d $DbName --encoding=UTF8 --clean --if-exists -f $DumpFile
    if ($LASTEXITCODE -ne 0) {
        Write-Error "[BACKUP-FATAL] pg_dump.exe failed with exit code $LASTEXITCODE"
        exit 1
    }

    $LocalNbStorage = Join-Path $ProjectRoot "data\nocobase_storage"
    if (Test-Path $LocalNbStorage) {
        $NbDst = Join-Path $OutputDir "nocobase_storage_dir"
        New-Item -ItemType Directory -Force -Path $NbDst | Out-Null
        Copy-Item -Recurse -Force "$LocalNbStorage\*" $NbDst
    }
}

if (-not (Test-Path $DumpFile) -or (Get-Item $DumpFile).Length -lt 64) {
    Write-Error "[BACKUP-FATAL] Database dump '$DumpFile' is missing or empty!"
    exit 1
}

# 4. 备份最小权限角色脚本 (00_roles.sql)、编排配置与 NocoBase 元数据
$RolesSqlSrc = Join-Path $ProjectRoot "db\init\00_roles.sql"
if (Test-Path $RolesSqlSrc) {
    Copy-Item -Force $RolesSqlSrc (Join-Path $OutputDir "00_roles.sql")
}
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

# 5. 备份网关 WAL 缓冲文件 (wal_buffer.jsonl + wal_quarantine.jsonl)
$WalOut = Join-Path $OutputDir "gateway_wal"
New-Item -ItemType Directory -Force -Path $WalOut | Out-Null
$WalDir = Join-Path $ProjectRoot "data\gateway"
if (Test-Path $WalDir) {
    foreach ($wf in Get-ChildItem -File $WalDir -Filter "*.jsonl") {
        Copy-Item -Force $wf.FullName (Join-Path $WalOut $wf.Name)
    }
}

# 6. 写入备份元数据与无 BOM UTF-8 SHA-256 校验清单
$MetaJson = @{
    version = "2.0.0"
    mode = $ResolvedMode
    dbName = $DbName
    createdAt = (Get-Date).ToUniversalTime().ToString("o")
} | ConvertTo-Json -Depth 4
[System.IO.File]::WriteAllText((Join-Path $OutputDir "snapshot_meta.json"), $MetaJson, $Utf8NoBom)

$ManifestPath = Join-Path $OutputDir "MANIFEST_SHA256.txt"
$ManifestLines = New-Object System.Collections.Generic.List[string]
Get-ChildItem -Recurse -File $OutputDir | Where-Object { $_.Name -ne "MANIFEST_SHA256.txt" } | Sort-Object FullName | ForEach-Object {
    $hash = (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLowerInvariant()
    $relPath = $_.FullName.Substring($OutputDir.Length + 1).Replace("\", "/")
    $ManifestLines.Add("$hash  $relPath")
}
[System.IO.File]::WriteAllLines($ManifestPath, $ManifestLines, $Utf8NoBom)

Write-Host "[BACKUP] Snapshot succeeded ($($ManifestLines.Count) files hashed). Manifest: $ManifestPath"
exit 0

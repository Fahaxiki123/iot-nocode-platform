# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0 Hardened — #18 & Addendum Fixed)
# Windows 异机恢复与一致性核验脚本 (PowerShell 5.1+)
#
# 修复与保障：
#   1. 强制要求 MANIFEST_SHA256.txt 与 postgres_<db>.sql 同时存在且全部哈希校验通过，缺一即刻报错退出 1！
#   2. 恢复数据库与 WAL 缓冲前，先停止运行中的 iot-gateway / nocobase-app，严防活动网关进程覆盖刚恢复的 WAL！
#   3. 同时支持 Docker 容器模式（含 nocobase_storage 卷恢复）与原生 PostgreSQL 16 模式 (D:\Tools\pgsql16 :15432)。
#   4. 严格检查 psql ON_ERROR_STOP=1 与每条命令的 $LASTEXITCODE。
# ==============================================================================
param(
    [Parameter(Mandatory = $true)]
    [string]$SnapshotDir,
    [ValidateSet("Auto", "Docker", "Native")]
    [string]$Mode = "Auto",
    [string]$PgContainer = "iot-postgres-db",
    [string]$NocobaseVolume = "iot_platform_nocobase_storage",
    [string]$PgHost = "127.0.0.1",
    [int]$PgPort = 15432,
    [string]$DbUser = "",
    [string]$DbName = "",
    [switch]$SkipStopLocalGateway
)

$ErrorActionPreference = "Stop"
$ProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)

if (-not (Test-Path $SnapshotDir)) {
    Write-Error "[RESTORE-FATAL] Snapshot directory not found: $SnapshotDir"
    exit 1
}

# 1. 自动读取项目或快照中的 .env
$EnvMap = @{}
foreach ($envCandidate in @((Join-Path $ProjectRoot ".env"), (Join-Path $SnapshotDir ".env"))) {
    if (Test-Path $envCandidate) {
        foreach ($line in [System.IO.File]::ReadAllLines($envCandidate)) {
            $trimmed = $line.Trim()
            if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) { continue }
            $eq = $trimmed.IndexOf("=")
            if ($eq -gt 0) {
                $k = $trimmed.Substring(0, $eq).Trim()
                $v = $trimmed.Substring($eq + 1).Trim().Trim('"').Trim("'")
                if (-not $EnvMap.ContainsKey($k)) { $EnvMap[$k] = $v }
            }
        }
    }
}

if ([string]::IsNullOrWhiteSpace($DbName)) {
    $DbName = if ($EnvMap.ContainsKey("POSTGRES_DB")) { $EnvMap["POSTGRES_DB"] } else { "iot_platform" }
}
if ([string]::IsNullOrWhiteSpace($DbUser)) {
    $DbUser = if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER")) { $EnvMap["POSTGRES_SUPERUSER"] } elseif ($EnvMap.ContainsKey("POSTGRES_USER")) { $EnvMap["POSTGRES_USER"] } else { "postgres" }
}

# 2. 强制校验 MANIFEST_SHA256.txt 完整性（缺失或篡改立即退出 1）
$ManifestPath = Join-Path $SnapshotDir "MANIFEST_SHA256.txt"
if (-not (Test-Path $ManifestPath)) {
    Write-Error "[RESTORE-FATAL] Mandatory MANIFEST_SHA256.txt is missing in '$SnapshotDir'!"
    exit 1
}

$VerifiedCount = 0
foreach ($line in [System.IO.File]::ReadAllLines($ManifestPath)) {
    $trimmed = $line.Trim()
    if ($trimmed.Length -eq 0) { continue }
    if ($trimmed -match "^([0-9A-Fa-f]{64})\s+(.+)$") {
        $expected = $Matches[1].ToLowerInvariant()
        $rel = $Matches[2].Replace("/", "\")
        $target = Join-Path $SnapshotDir $rel
        if (-not (Test-Path $target)) {
            Write-Error "[RESTORE-FATAL] File listed in manifest is missing: $rel"
            exit 1
        }
        $actual = (Get-FileHash -Algorithm SHA256 $target).Hash.ToLowerInvariant()
        if ($expected -ne $actual) {
            Write-Error "[RESTORE-FATAL] SHA-256 mismatch on '$rel' (expected $expected, got $actual)"
            exit 1
        }
        $VerifiedCount++
    } else {
        Write-Error "[RESTORE-FATAL] Malformed line in MANIFEST_SHA256.txt: $trimmed"
        exit 1
    }
}
if ($VerifiedCount -eq 0) {
    Write-Error "[RESTORE-FATAL] MANIFEST_SHA256.txt contains zero valid entries!"
    exit 1
}
Write-Host "[RESTORE] SHA-256 manifest verified ($VerifiedCount files)."

$DumpFile = Join-Path $SnapshotDir "postgres_${DbName}.sql"
if (-not (Test-Path $DumpFile) -or (Get-Item $DumpFile).Length -lt 64) {
    Write-Error "[RESTORE-FATAL] Mandatory PostgreSQL dump '$DumpFile' is missing or empty!"
    exit 1
}

# 3. 判定运行模式（Docker vs Native）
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
    $ResolvedMode = if ($ContainerRunning) { "Docker" } else { "Native" }
}

# 4. 关键步骤：在恢复 PG 与 WAL 之前，先停止 iot-gateway 与 nocobase-app，防止运行中网关清空刚恢复的 WAL！
$WasGatewayContainerRunning = $false
$WasNocobaseContainerRunning = $false
if ($ResolvedMode -eq "Docker") {
    $runningAll = & docker ps --format "{{.Names}}"
    if ($LASTEXITCODE -ne 0 -or -not ($runningAll -contains $PgContainer)) {
        Write-Error "[RESTORE-FATAL] Container '$PgContainer' is not running. Start 'docker compose up -d postgres-db' first."
        exit 1
    }
    if ($runningAll -contains "iot-gateway") {
        $WasGatewayContainerRunning = $true
        Write-Host "[RESTORE] Stopping container iot-gateway before WAL & DB restore..."
        & docker stop iot-gateway | Out-Null
        if ($LASTEXITCODE -ne 0) { exit 1 }
    }
    if ($runningAll -contains "iot-nocobase-app") {
        $WasNocobaseContainerRunning = $true
        Write-Host "[RESTORE] Stopping container iot-nocobase-app before DB & storage restore..."
        & docker stop iot-nocobase-app | Out-Null
        if ($LASTEXITCODE -ne 0) { exit 1 }
    }
} elseif (-not $SkipStopLocalGateway) {
    $LocalGwProcs = Get-Process -Name "iot-gateway" -ErrorAction SilentlyContinue
    if ($LocalGwProcs) {
        Write-Host "[RESTORE] Stopping local iot-gateway.exe process before WAL & DB restore..."
        $LocalGwProcs | Stop-Process -Force
        Start-Sleep -Milliseconds 400
    }
}

# 5. 恢复网关 WAL 文件 (wal_buffer.jsonl & wal_quarantine.jsonl)
$WalSnap = Join-Path $SnapshotDir "gateway_wal"
$WalDst = Join-Path $ProjectRoot "data\gateway"
New-Item -ItemType Directory -Force -Path $WalDst | Out-Null
foreach ($existingWal in Get-ChildItem -File $WalDst -Filter "*.jsonl" -ErrorAction SilentlyContinue) {
    Remove-Item -Force $existingWal.FullName
}
if (Test-Path $WalSnap) {
    foreach ($wf in Get-ChildItem -File $WalSnap -Filter "*.jsonl") {
        Copy-Item -Force $wf.FullName (Join-Path $WalDst $wf.Name)
    }
    Write-Host "[RESTORE] Restored gateway WAL files to $WalDst"
}

# 6. 恢复最小权限角色 (00_roles.sql)、PostgreSQL 16 数据库（保留 iot_migrator 表与函数所有权）与 nocobase_storage 卷
$RolesSqlCandidate = Join-Path $SnapshotDir "00_roles.sql"
if (-not (Test-Path $RolesSqlCandidate)) {
    $FallbackRoles = Join-Path $ProjectRoot "db\init\00_roles.sql"
    if (Test-Path $FallbackRoles) { $RolesSqlCandidate = $FallbackRoles }
}

if ($ResolvedMode -eq "Docker") {
    if (Test-Path $RolesSqlCandidate) {
        & docker cp $RolesSqlCandidate "${PgContainer}:/tmp/iot_00_roles.sql"
        if ($LASTEXITCODE -ne 0) { exit 1 }
        & docker exec $PgContainer psql -U $DbUser -d $DbName -v ON_ERROR_STOP=1 -f /tmp/iot_00_roles.sql
        $rExit = $LASTEXITCODE
        & docker exec $PgContainer rm -f /tmp/iot_00_roles.sql 2>$null
        if ($rExit -ne 0) {
            Write-Error "[RESTORE-FATAL] Failed to initialize non-superuser roles from 00_roles.sql!"
            exit 1
        }
    }
    Write-Host "[RESTORE] Copying & executing SQL dump inside container '$PgContainer'..."
    & docker cp $DumpFile "${PgContainer}:/tmp/iot_restore.sql"
    if ($LASTEXITCODE -ne 0) {
        Write-Error "[RESTORE-FATAL] docker cp to '$PgContainer' failed!"
        exit 1
    }
    & docker exec $PgContainer psql -U $DbUser -d $DbName -v ON_ERROR_STOP=1 -f /tmp/iot_restore.sql
    $psqlExit = $LASTEXITCODE
    & docker exec $PgContainer rm -f /tmp/iot_restore.sql 2>$null
    if ($psqlExit -ne 0) {
        Write-Error "[RESTORE-FATAL] psql restore failed with exit code $psqlExit"
        exit 1
    }

    $VolArchive = Join-Path $SnapshotDir "nocobase_storage.tar"
    if (Test-Path $VolArchive) {
        Write-Host "[RESTORE] Restoring Docker volume '$NocobaseVolume'..."
        & docker run --rm -v "${NocobaseVolume}:/vol" -v "${SnapshotDir}:/backup:ro" alpine:3.20 sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xf /backup/nocobase_storage.tar -C /vol"
        if ($LASTEXITCODE -ne 0) {
            Write-Error "[RESTORE-FATAL] Failed to restore volume '$NocobaseVolume'!"
            exit 1
        }
    }

    if ($WasNocobaseContainerRunning) {
        & docker start iot-nocobase-app | Out-Null
        if ($LASTEXITCODE -ne 0) { exit 1 }
    }
    if ($WasGatewayContainerRunning) {
        & docker start iot-gateway | Out-Null
        if ($LASTEXITCODE -ne 0) { exit 1 }
    }
} else {
    $PsqlExe = (Get-Command psql.exe -ErrorAction SilentlyContinue).Source
    if (-not $PsqlExe -and (Test-Path "D:\Tools\pgsql16\bin\psql.exe")) {
        $PsqlExe = "D:\Tools\pgsql16\bin\psql.exe"
    }
    if (-not $PsqlExe) {
        Write-Error "[RESTORE-FATAL] Neither running container '$PgContainer' nor native psql.exe found!"
        exit 1
    }
    if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER_PASSWORD") -and -not $env:PGPASSWORD) {
        $env:PGPASSWORD = $EnvMap["POSTGRES_SUPERUSER_PASSWORD"]
    }
    $env:PGCLIENTENCODING = "UTF8"

    # 确保目标库存在
    $DbExists = & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d postgres -tAc "SELECT 1 FROM pg_database WHERE datname = '$DbName'"
    if ($LASTEXITCODE -ne 0) {
        Write-Error "[RESTORE-FATAL] Cannot connect to PostgreSQL at ${PgHost}:${PgPort}"
        exit 1
    }
    if (($DbExists | Out-String).Trim() -ne "1") {
        & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE `"$DbName`" ENCODING 'UTF8';"
        if ($LASTEXITCODE -ne 0) { exit 1 }
    }

    if (Test-Path $RolesSqlCandidate) {
        Write-Host "[RESTORE] Ensuring least-privilege roles (00_roles.sql) exist before restoring ownership..."
        & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d $DbName -v ON_ERROR_STOP=1 -f $RolesSqlCandidate
        if ($LASTEXITCODE -ne 0) {
            Write-Error "[RESTORE-FATAL] Failed to apply 00_roles.sql (exit code $LASTEXITCODE)"
            exit 1
        }
    }

    Write-Host "[RESTORE] Restoring SQL dump into native PostgreSQL ${PgHost}:${PgPort}/$DbName..."
    & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d $DbName -v ON_ERROR_STOP=1 -f $DumpFile
    if ($LASTEXITCODE -ne 0) {
        Write-Error "[RESTORE-FATAL] Native psql restore failed with exit code $LASTEXITCODE"
        exit 1
    }

    $NbSnapDir = Join-Path $SnapshotDir "nocobase_storage_dir"
    if (Test-Path $NbSnapDir) {
        $LocalNbDst = Join-Path $ProjectRoot "data\nocobase_storage"
        if (Test-Path $LocalNbDst) { Remove-Item -Recurse -Force $LocalNbDst }
        New-Item -ItemType Directory -Force -Path $LocalNbDst | Out-Null
        Copy-Item -Recurse -Force "$NbSnapDir\*" $LocalNbDst
    }
}

Write-Host "[RESTORE] Full database, WAL, and storage restore completed cleanly."
exit 0

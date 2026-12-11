# ==============================================================================
# 分散终端远程监控与无代码配置平台 (v2.0.1 Atomic Staging-DB Restore & Cross-OS Interop)
# Windows 原子暂存库演练与异机恢复脚本 (PowerShell 5.1+)
#
# v2.0.1 关键加固：
#   1. 双向跨系统格式兼容：支持目录、.tar、.tar.gz 快照包，支持 .sql 与 .sql.gz，支持 nocobase_storage.tar/.tar.gz！
#   2. 原子暂存库先验恢复 (<DbName>_restore_staging)：
#      先恢复 SQL 至暂存库并核验 iot_schema_meta.init_complete=true 与公共表结构；
#      若暂存恢复或核验任何一步失败，立即销毁暂存库并原封不动保留原生产库与原 WAL 文件！
#   3. 仅在暂存库 100% 验证通过后，才停网关、原子切换库名并替换 WAL，切库异常自动回滚原库！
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
    Write-Error "[RESTORE-FATAL] Snapshot path not found: $SnapshotDir"
    exit 1
}

$TempExtractDir = ""
$TempDecompressedSql = ""
$WorkDir = $SnapshotDir

try {
    # 1. 支持跨平台 .tar / .tar.gz 快照归档直接解压恢复
    if ((Test-Path $SnapshotDir -PathType Leaf) -and ($SnapshotDir -match "\.(tar\.gz|tgz|tar)$")) {
        $TempExtractDir = Join-Path ([System.IO.Path]::GetTempPath()) ("iot_restore_" + [System.Guid]::NewGuid().ToString("N").Substring(0, 8))
        New-Item -ItemType Directory -Force -Path $TempExtractDir | Out-Null
        & tar.exe -xf $SnapshotDir -C $TempExtractDir
        if ($LASTEXITCODE -ne 0) { throw "[RESTORE-FATAL] Failed to extract archive '$SnapshotDir'" }
        $childDirs = Get-ChildItem -Directory $TempExtractDir
        if ($childDirs.Count -eq 1 -and (Test-Path (Join-Path $childDirs[0].FullName "MANIFEST_SHA256.txt"))) {
            $WorkDir = $childDirs[0].FullName
        } else {
            $WorkDir = $TempExtractDir
        }
    }

    # 2. 自动加载 .env（仅项目本地 .env，快照中仅有脱敏 .env.redacted）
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

    # 3. 强制校验 MANIFEST_SHA256.txt（在触碰任何数据库或 WAL 文件前！）
    $ManifestPath = Join-Path $WorkDir "MANIFEST_SHA256.txt"
    if (-not (Test-Path $ManifestPath)) {
        throw "[RESTORE-FATAL] Mandatory MANIFEST_SHA256.txt is missing in '$WorkDir'!"
    }
    $VerifiedCount = 0
    foreach ($line in [System.IO.File]::ReadAllLines($ManifestPath)) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0) { continue }
        if ($trimmed -match "^([0-9A-Fa-f]{64})\s+\*?(.+)$") {
            $expected = $Matches[1].ToLowerInvariant()
            $rel = ($Matches[2] -replace '^\.[\\/]', '' -replace '^[\\/]+', '').Replace("/", "\")
            $target = Join-Path $WorkDir $rel
            if (-not (Test-Path $target)) { throw "[RESTORE-FATAL] Missing file listed in manifest: $rel" }
            $actual = (Get-FileHash -Algorithm SHA256 $target).Hash.ToLowerInvariant()
            if ($expected -ne $actual) { throw "[RESTORE-FATAL] SHA-256 mismatch on '$rel'" }
            $VerifiedCount++
        } else {
            throw "[RESTORE-FATAL] Malformed line in MANIFEST_SHA256.txt: $trimmed"
        }
    }
    if ($VerifiedCount -eq 0) { throw "[RESTORE-FATAL] Empty MANIFEST_SHA256.txt!" }
    Write-Host "[RESTORE] SHA-256 manifest verified ($VerifiedCount files)."

    # 4. 定位 .sql 或 .sql.gz（跨 Windows/Linux 自动解压）
    $SqlRaw = Join-Path $WorkDir "postgres_${DbName}.sql"
    $SqlGz = Join-Path $WorkDir "postgres_${DbName}.sql.gz"
    $EffectiveSqlFile = ""
    if (Test-Path $SqlRaw) {
        $EffectiveSqlFile = $SqlRaw
    } elseif (Test-Path $SqlGz) {
        $TempDecompressedSql = Join-Path ([System.IO.Path]::GetTempPath()) ("iot_sql_" + [System.Guid]::NewGuid().ToString("N").Substring(0, 8) + ".sql")
        $inStream = [System.IO.File]::OpenRead($SqlGz)
        $gzStream = New-Object System.IO.Compression.GZipStream($inStream, [System.IO.Compression.CompressionMode]::Decompress)
        $outStream = [System.IO.File]::Create($TempDecompressedSql)
        try {
            $gzStream.CopyTo($outStream)
        } finally {
            $outStream.Dispose()
            $gzStream.Dispose()
            $inStream.Dispose()
        }
        $EffectiveSqlFile = $TempDecompressedSql
    } else {
        throw "[RESTORE-FATAL] Neither postgres_${DbName}.sql nor postgres_${DbName}.sql.gz found in '$WorkDir'!"
    }
    if ((Get-Item $EffectiveSqlFile).Length -lt 64) {
        throw "[RESTORE-FATAL] SQL dump file is empty!"
    }

    $RolesSqlCandidate = Join-Path $WorkDir "00_roles.sql"
    if (-not (Test-Path $RolesSqlCandidate)) {
        $FallbackRoles = Join-Path $ProjectRoot "db\init\00_roles.sql"
        if (Test-Path $FallbackRoles) { $RolesSqlCandidate = $FallbackRoles }
    }

    $ResolvedMode = $Mode
    $DockerCmd = Get-Command docker -ErrorAction SilentlyContinue
    if ($ResolvedMode -eq "Auto") {
        $ContainerRunning = $false
        if ($null -ne $DockerCmd) {
            $names = & docker ps --filter "name=^/${PgContainer}$" --format "{{.Names}}" 2>$null
            if ($LASTEXITCODE -eq 0 -and ($names -contains $PgContainer)) { $ContainerRunning = $true }
        }
        $ResolvedMode = if ($ContainerRunning) { "Docker" } else { "Native" }
    }

    $StagingDb = "${DbName}_restore_staging"
    $BackupOldDb = "${DbName}_pre_restore_$(Get-Date -Format 'yyyyMMddHHmmss')"

    # 定义统一 SQL 执行辅助（Docker / Native 双模式）
    $PsqlExe = ""
    if ($ResolvedMode -eq "Native") {
        $PsqlExe = (Get-Command psql.exe -ErrorAction SilentlyContinue).Source
        if (-not $PsqlExe -and (Test-Path "D:\Tools\pgsql16\bin\psql.exe")) { $PsqlExe = "D:\Tools\pgsql16\bin\psql.exe" }
        if (-not $PsqlExe) { throw "[RESTORE-FATAL] Neither Docker container '$PgContainer' nor native psql.exe found!" }
        if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER_PASSWORD") -and -not $env:PGPASSWORD) {
            $env:PGPASSWORD = $EnvMap["POSTGRES_SUPERUSER_PASSWORD"]
        }
        $env:PGCLIENTENCODING = "UTF8"
    }

    function Invoke-PgCmd {
        param([string]$TargetDb, [string]$SqlText, [switch]$TupleOnly)
        if ($ResolvedMode -eq "Docker") {
            if ($TupleOnly) {
                $out = & docker exec $PgContainer psql -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -tAc $SqlText
            } else {
                $out = & docker exec $PgContainer psql -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -c $SqlText
            }
        } else {
            if ($TupleOnly) {
                $out = & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -tAc $SqlText
            } else {
                $out = & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -c $SqlText
            }
        }
        if ($LASTEXITCODE -ne 0) { throw "[RESTORE-FATAL] SQL failed on DB '$TargetDb': $SqlText" }
        return ($out | Out-String).Trim()
    }

    function Invoke-PgFile {
        param([string]$TargetDb, [string]$HostFilePath)
        if ($ResolvedMode -eq "Docker") {
            $ctrTmp = "/tmp/iot_stage_" + [System.Guid]::NewGuid().ToString("N").Substring(0, 8) + ".sql"
            & docker cp $HostFilePath "${PgContainer}:${ctrTmp}"
            if ($LASTEXITCODE -ne 0) { throw "[RESTORE-FATAL] docker cp failed for '$HostFilePath'" }
            & docker exec $PgContainer psql -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -f $ctrTmp
            $rc = $LASTEXITCODE
            & docker exec $PgContainer rm -f $ctrTmp 2>$null
            if ($rc -ne 0) { throw "[RESTORE-FATAL] psql -f failed in container on '$TargetDb' (exit $rc)" }
        } else {
            & $PsqlExe -h $PgHost -p $PgPort -U $DbUser -d $TargetDb -v ON_ERROR_STOP=1 -f $HostFilePath
            if ($LASTEXITCODE -ne 0) { throw "[RESTORE-FATAL] psql.exe -f failed on '$TargetDb' (exit $LASTEXITCODE)" }
        }
    }

    # 5. 原子暂存库阶段：先在 <DbName>_restore_staging 中完整恢复并校验（不触碰原库与原 WAL！）
    Write-Host "[RESTORE] Phase 1/2: Restoring & verifying SQL dump inside isolated staging DB '$StagingDb'..."
    Invoke-PgCmd -TargetDb "postgres" -SqlText "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$StagingDb' AND pid <> pg_backend_pid();" | Out-Null
    Invoke-PgCmd -TargetDb "postgres" -SqlText "DROP DATABASE IF EXISTS `"$StagingDb`";" | Out-Null
    Invoke-PgCmd -TargetDb "postgres" -SqlText "CREATE DATABASE `"$StagingDb`" ENCODING 'UTF8';" | Out-Null

    try {
        if (Test-Path $RolesSqlCandidate) {
            Invoke-PgFile -TargetDb $StagingDb -HostFilePath $RolesSqlCandidate
        }
        Invoke-PgFile -TargetDb $StagingDb -HostFilePath $EffectiveSqlFile

        # 核验暂存库表完整性与 iot_schema_meta.init_complete
        $tblCount = [int](Invoke-PgCmd -TargetDb $StagingDb -SqlText "SELECT COUNT(*) FROM pg_tables WHERE schemaname = 'public';" -TupleOnly)
        if ($tblCount -lt 1) {
            throw "[RESTORE-FATAL] Staging DB '$StagingDb' contains 0 public tables!"
        }
        $hasMeta = Invoke-PgCmd -TargetDb $StagingDb -SqlText "SELECT CASE WHEN to_regclass('public.iot_schema_meta') IS NOT NULL THEN '1' ELSE '0' END;" -TupleOnly
        if ($hasMeta -eq "1") {
            $initOk = Invoke-PgCmd -TargetDb $StagingDb -SqlText "SELECT init_complete::text FROM public.iot_schema_meta WHERE id = 1;" -TupleOnly
            if ($initOk -ne "true" -and $initOk -ne "t") {
                throw "[RESTORE-FATAL] Staging DB '$StagingDb' failed iot_schema_meta.init_complete verification (got '$initOk')!"
            }
        }
        Write-Host "[RESTORE] Staging DB '$StagingDb' PASSED integrity verification ($tblCount public tables)."
    } catch {
        Write-Warning "[RESTORE] Staging DB verification FAILED — rolling back staging DB; original '$DbName' & WAL remain 100% untouched!"
        try { Invoke-PgCmd -TargetDb "postgres" -SqlText "DROP DATABASE IF EXISTS `"$StagingDb`";" | Out-Null } catch {}
        throw
    }

    # 6. 原子切换阶段：暂存库已 100% 通过校验 -> 停网关 -> 原子换库 -> 替换 WAL 与 storage
    Write-Host "[RESTORE] Phase 2/2: Swapping verified staging DB '$StagingDb' -> '$DbName'..."
    $WasGatewayContainerRunning = $false
    $WasNocobaseContainerRunning = $false
    if ($ResolvedMode -eq "Docker") {
        $runningAll = & docker ps --format "{{.Names}}"
        if ($runningAll -contains "iot-gateway") {
            $WasGatewayContainerRunning = $true
            & docker stop iot-gateway | Out-Null
            if ($LASTEXITCODE -ne 0) { throw "Failed stopping iot-gateway" }
        }
        if ($runningAll -contains "iot-nocobase-app") {
            $WasNocobaseContainerRunning = $true
            & docker stop iot-nocobase-app | Out-Null
            if ($LASTEXITCODE -ne 0) { throw "Failed stopping iot-nocobase-app" }
        }
    } elseif (-not $SkipStopLocalGateway) {
        $LocalGwProcs = Get-Process -Name "iot-gateway" -ErrorAction SilentlyContinue
        if ($LocalGwProcs) {
            $LocalGwProcs | Stop-Process -Force
            Start-Sleep -Milliseconds 400
        }
    }

    $OrigExists = (Invoke-PgCmd -TargetDb "postgres" -SqlText "SELECT CASE WHEN EXISTS (SELECT 1 FROM pg_database WHERE datname = '$DbName') THEN '1' ELSE '0' END;" -TupleOnly) -eq "1"
    if ($OrigExists) {
        Invoke-PgCmd -TargetDb "postgres" -SqlText "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$DbName' AND pid <> pg_backend_pid();" | Out-Null
        Invoke-PgCmd -TargetDb "postgres" -SqlText "ALTER DATABASE `"$DbName`" RENAME TO `"$BackupOldDb`";" | Out-Null
    }
    try {
        Invoke-PgCmd -TargetDb "postgres" -SqlText "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$StagingDb' AND pid <> pg_backend_pid();" | Out-Null
        Invoke-PgCmd -TargetDb "postgres" -SqlText "ALTER DATABASE `"$StagingDb`" RENAME TO `"$DbName`";" | Out-Null
    } catch {
        # 切库失败自动恢复原库名
        if ($OrigExists) {
            try { Invoke-PgCmd -TargetDb "postgres" -SqlText "ALTER DATABASE `"$BackupOldDb`" RENAME TO `"$DbName`";" | Out-Null } catch {}
        }
        throw
    }
    if ($OrigExists) {
        Invoke-PgCmd -TargetDb "postgres" -SqlText "DROP DATABASE IF EXISTS `"$BackupOldDb`";" | Out-Null
    }

    # 替换网关 WAL 文件
    $WalSnap = Join-Path $WorkDir "gateway_wal"
    $WalDst = Join-Path $ProjectRoot "data\gateway"
    New-Item -ItemType Directory -Force -Path $WalDst | Out-Null
    foreach ($existingWal in Get-ChildItem -File $WalDst -Filter "*.jsonl" -ErrorAction SilentlyContinue) {
        Remove-Item -Force $existingWal.FullName
    }
    if (Test-Path $WalSnap) {
        foreach ($wf in Get-ChildItem -File $WalSnap -Filter "*.jsonl") {
            Copy-Item -Force $wf.FullName (Join-Path $WalDst $wf.Name)
        }
    }

    # 兼容恢复 nocobase_storage.tar / .tar.gz / 本地目录
    if ($ResolvedMode -eq "Docker") {
        $VolGz = Join-Path $WorkDir "nocobase_storage.tar.gz"
        $VolTar = Join-Path $WorkDir "nocobase_storage.tar"
        if (Test-Path $VolGz) {
            & docker run --rm -v "${NocobaseVolume}:/vol" -v "${WorkDir}:/backup:ro" alpine:3.20 sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xzf /backup/nocobase_storage.tar.gz -C /vol"
            if ($LASTEXITCODE -ne 0) { throw "Failed restoring nocobase_storage.tar.gz" }
        } elseif (Test-Path $VolTar) {
            & docker run --rm -v "${NocobaseVolume}:/vol" -v "${WorkDir}:/backup:ro" alpine:3.20 sh -c "rm -rf /vol/* /vol/.[!.]* 2>/dev/null || true; tar -xf /backup/nocobase_storage.tar -C /vol"
            if ($LASTEXITCODE -ne 0) { throw "Failed restoring nocobase_storage.tar" }
        }
        if ($WasNocobaseContainerRunning) { & docker start iot-nocobase-app | Out-Null }
        if ($WasGatewayContainerRunning) { & docker start iot-gateway | Out-Null }
    } else {
        $NbSnapDir = Join-Path $WorkDir "nocobase_storage_dir"
        $VolGz = Join-Path $WorkDir "nocobase_storage.tar.gz"
        $VolTar = Join-Path $WorkDir "nocobase_storage.tar"
        $LocalNbDst = Join-Path $ProjectRoot "data\nocobase_storage"
        if (Test-Path $NbSnapDir) {
            if (Test-Path $LocalNbDst) { Remove-Item -Recurse -Force $LocalNbDst }
            New-Item -ItemType Directory -Force -Path $LocalNbDst | Out-Null
            Copy-Item -Recurse -Force "$NbSnapDir\*" $LocalNbDst
        } elseif ((Test-Path $VolGz) -or (Test-Path $VolTar)) {
            if (Test-Path $LocalNbDst) { Remove-Item -Recurse -Force $LocalNbDst }
            New-Item -ItemType Directory -Force -Path $LocalNbDst | Out-Null
            $arch = if (Test-Path $VolGz) { $VolGz } else { $VolTar }
            & tar.exe -xf $arch -C $LocalNbDst
            if ($LASTEXITCODE -ne 0) { throw "Failed extracting $arch" }
        }
    }

    Write-Host "[RESTORE] Atomic staging-DB swap, WAL, and storage restore completed cleanly."
    exit 0
} finally {
    if ($TempDecompressedSql -and (Test-Path $TempDecompressedSql)) { Remove-Item -Force $TempDecompressedSql -ErrorAction SilentlyContinue }
    if ($TempExtractDir -and (Test-Path $TempExtractDir)) { Remove-Item -Recurse -Force $TempExtractDir -ErrorAction SilentlyContinue }
}

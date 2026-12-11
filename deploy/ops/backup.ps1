# ==============================================================================
# 分散终端远程监控与无代码配置平台 (v2.0.1 Atomic & Redacted Backup)
# Windows 全量一致性快照备份脚本 (PowerShell 5.1+)
#
# v2.0.1 关键加固：
#   1. 独占子目录保护：始终写入全新独占子目录，失败时仅清理本次新建目录，绝不误删调用方已有目录！
#   2. 零明文密钥外泄：绝不拷贝明文 .env，仅输出脱敏 .env.redacted（设置 BACKUP_PASSPHRASE 时额外输出 AES-256 .env.enc）。
#   3. 支持 -Compress 输出 .sql.gz，与 Linux backup.sh / restore.sh 双向无缝互通。
#   4. 保留 iot_migrator 表与函数所有权，归档 00_roles.sql + WAL (含 quarantine) + nocobase_storage + 无 BOM SHA-256 清单。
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
    [string]$DbName = "",
    [switch]$Compress
)

$ErrorActionPreference = "Stop"
$Utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$ProjectRoot = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)

function Write-RedactedEnv {
    param([string]$SrcEnvPath, [string]$DstRedactedPath)
    $outLines = New-Object System.Collections.Generic.List[string]
    foreach ($line in [System.IO.File]::ReadAllLines($SrcEnvPath)) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) {
            $outLines.Add($line)
            continue
        }
        $eq = $line.IndexOf("=")
        if ($eq -gt 0) {
            $k = $line.Substring(0, $eq).Trim()
            if ($k -match "(PASSWORD|SECRET|KEY|TOKEN|PASSPHRASE|DSN|DATABASE_URL)") {
                $outLines.Add("${k}=***REDACTED***")
            } else {
                $outLines.Add($line)
            }
        } else {
            $outLines.Add($line)
        }
    }
    [System.IO.File]::WriteAllLines($DstRedactedPath, $outLines, $Utf8NoBom)
}

function Encrypt-EnvFile {
    param([string]$SrcEnvPath, [string]$DstEncPath, [string]$Passphrase)
    $plainBytes = [System.IO.File]::ReadAllBytes($SrcEnvPath)
    $salt = New-Object byte[] 16
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($salt)
    $kdf = New-Object System.Security.Cryptography.Rfc2898DeriveBytes($Passphrase, $salt, 120000, [System.Security.Cryptography.HashAlgorithmName]::SHA256)
    $aes = [System.Security.Cryptography.Aes]::Create()
    $aes.KeySize = 256
    $aes.Mode = [System.Security.Cryptography.CipherMode]::CBC
    $aes.Padding = [System.Security.Cryptography.PaddingMode]::PKCS7
    $aes.Key = $kdf.GetBytes(32)
    $aes.GenerateIV()
    $enc = $aes.CreateEncryptor()
    $cipherBytes = $enc.TransformFinalBlock($plainBytes, 0, $plainBytes.Length)
    $header = [System.Text.Encoding]::ASCII.GetBytes("IOTENV21")
    $outMs = New-Object System.IO.MemoryStream
    $outMs.Write($header, 0, $header.Length)
    $outMs.Write($salt, 0, $salt.Length)
    $outMs.Write($aes.IV, 0, $aes.IV.Length)
    $outMs.Write($cipherBytes, 0, $cipherBytes.Length)
    [System.IO.File]::WriteAllBytes($DstEncPath, $outMs.ToArray())
    $aes.Dispose()
    $kdf.Dispose()
    $outMs.Dispose()
}

# 1. 读取 .env 仅用于确定默认库名与连接用户（绝不回写明文到备份目录！）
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

# 2. 独占子目录策略：若目标路径已存在则在其下创建全新独占子目录，失败时仅清理本次自建目录
$Timestamp = (Get-Date).ToUniversalTime().ToString("yyyyMMdd_HHmmss")
$RandHex = [System.Guid]::NewGuid().ToString("N").Substring(0, 8)
if ([string]::IsNullOrWhiteSpace($OutputDir)) {
    $RunDir = Join-Path $ProjectRoot "backups\backup_${Timestamp}_${RandHex}"
} elseif (Test-Path $OutputDir) {
    $RunDir = Join-Path $OutputDir "backup_${Timestamp}_${RandHex}"
} else {
    $RunDir = $OutputDir
}

New-Item -ItemType Directory -Force -Path $RunDir | Out-Null
$BackupSucceeded = $false

try {
    Write-Host "[BACKUP] Creating v2.0.1 verified snapshot in exclusive dir: $RunDir"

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

    $RawSqlFile = Join-Path $RunDir "postgres_${DbName}.sql"
    if ($ResolvedMode -eq "Docker") {
        if ($null -eq $DockerCmd) { throw "[BACKUP-FATAL] Docker CLI not available." }
        $names = & docker ps --filter "name=^/${PgContainer}$" --format "{{.Names}}"
        if ($LASTEXITCODE -ne 0 -or -not ($names -contains $PgContainer)) {
            throw "[BACKUP-FATAL] PostgreSQL container '$PgContainer' is not running."
        }
        & docker exec $PgContainer sh -c "pg_dump -U '$DbUser' -d '$DbName' --clean --if-exists > /tmp/iot_backup.sql"
        if ($LASTEXITCODE -ne 0) { throw "[BACKUP-FATAL] docker exec pg_dump failed (exit $LASTEXITCODE)" }
        & docker cp "${PgContainer}:/tmp/iot_backup.sql" $RawSqlFile
        $cpExit = $LASTEXITCODE
        & docker exec $PgContainer rm -f /tmp/iot_backup.sql 2>$null
        if ($cpExit -ne 0) { throw "[BACKUP-FATAL] docker cp SQL dump failed (exit $cpExit)" }

        $VolCheck = & docker volume ls --filter "name=^${NocobaseVolume}$" --format "{{.Name}}"
        if ($LASTEXITCODE -eq 0 -and ($VolCheck -contains $NocobaseVolume)) {
            & docker run --rm -v "${NocobaseVolume}:/vol:ro" -v "${RunDir}:/backup" alpine:3.20 tar -czf /backup/nocobase_storage.tar.gz -C /vol .
            if ($LASTEXITCODE -ne 0) { throw "[BACKUP-FATAL] Failed to archive volume '$NocobaseVolume'" }
        }
    } else {
        $PgDumpExe = (Get-Command pg_dump.exe -ErrorAction SilentlyContinue).Source
        if (-not $PgDumpExe -and (Test-Path "D:\Tools\pgsql16\bin\pg_dump.exe")) {
            $PgDumpExe = "D:\Tools\pgsql16\bin\pg_dump.exe"
        }
        if (-not $PgDumpExe) { throw "[BACKUP-FATAL] Neither Docker container '$PgContainer' nor native pg_dump.exe found!" }
        if ($EnvMap.ContainsKey("POSTGRES_SUPERUSER_PASSWORD") -and -not $env:PGPASSWORD) {
            $env:PGPASSWORD = $EnvMap["POSTGRES_SUPERUSER_PASSWORD"]
        }
        $env:PGCLIENTENCODING = "UTF8"
        Write-Host "[BACKUP] Dumping native PostgreSQL '$DbName' from ${PgHost}:${PgPort} (preserving iot_migrator ownership)..."
        & $PgDumpExe -h $PgHost -p $PgPort -U $DbUser -d $DbName --encoding=UTF8 --clean --if-exists -f $RawSqlFile
        if ($LASTEXITCODE -ne 0) { throw "[BACKUP-FATAL] pg_dump.exe failed (exit $LASTEXITCODE)" }

        $LocalNbStorage = Join-Path $ProjectRoot "data\nocobase_storage"
        if (Test-Path $LocalNbStorage) {
            $NbDst = Join-Path $RunDir "nocobase_storage_dir"
            New-Item -ItemType Directory -Force -Path $NbDst | Out-Null
            Copy-Item -Recurse -Force "$LocalNbStorage\*" $NbDst
        }
    }

    if (-not (Test-Path $RawSqlFile) -or (Get-Item $RawSqlFile).Length -lt 64) {
        throw "[BACKUP-FATAL] Database dump '$RawSqlFile' is missing or empty!"
    }

    # 可选输出跨平台 .sql.gz
    if ($Compress) {
        $GzPath = "${RawSqlFile}.gz"
        $inStream = [System.IO.File]::OpenRead($RawSqlFile)
        $outStream = [System.IO.File]::Create($GzPath)
        $gzStream = New-Object System.IO.Compression.GZipStream($outStream, [System.IO.Compression.CompressionLevel]::Optimal)
        try {
            $inStream.CopyTo($gzStream)
        } finally {
            $gzStream.Dispose()
            $outStream.Dispose()
            $inStream.Dispose()
        }
        Remove-Item -Force $RawSqlFile
    }

    # 3. 备份角色脚本 (00_roles.sql / 00_roles.sh)、编排配置与脱敏 .env.redacted（严禁含明文 .env！）
    foreach ($roleRel in @("db\init\00_roles.sql", "db\init\00_roles.sh")) {
        $rSrc = Join-Path $ProjectRoot $roleRel
        if (Test-Path $rSrc) { Copy-Item -Force $rSrc (Join-Path $RunDir (Split-Path -Leaf $rSrc)) }
    }
    foreach ($rel in @("docker-compose.yml", ".env.example")) {
        $src = Join-Path $ProjectRoot $rel
        if (Test-Path $src) { Copy-Item -Force $src (Join-Path $RunDir $rel) }
    }
    if (Test-Path $EnvFile) {
        Write-RedactedEnv -SrcEnvPath $EnvFile -DstRedactedPath (Join-Path $RunDir ".env.redacted")
        $Pass = if (-not [string]::IsNullOrWhiteSpace($env:BACKUP_PASSPHRASE)) { $env:BACKUP_PASSPHRASE } elseif ($EnvMap.ContainsKey("BACKUP_PASSPHRASE")) { $EnvMap["BACKUP_PASSPHRASE"] } else { "" }
        if (-not [string]::IsNullOrWhiteSpace($Pass)) {
            Encrypt-EnvFile -SrcEnvPath $EnvFile -DstEncPath (Join-Path $RunDir ".env.enc") -Passphrase $Pass
        }
    }
    foreach ($dirRel in @("nocobase", "deploy\nginx", "deploy\caddy", "deploy\security")) {
        $srcDir = Join-Path $ProjectRoot $dirRel
        if (Test-Path $srcDir) {
            $dstDir = Join-Path $RunDir $dirRel
            New-Item -ItemType Directory -Force -Path $dstDir | Out-Null
            Copy-Item -Recurse -Force "$srcDir\*" $dstDir
        }
    }

    # 4. 备份网关 WAL 缓冲文件 (wal_buffer.jsonl + wal_quarantine.jsonl)
    $WalOut = Join-Path $RunDir "gateway_wal"
    New-Item -ItemType Directory -Force -Path $WalOut | Out-Null
    $WalDir = Join-Path $ProjectRoot "data\gateway"
    if (Test-Path $WalDir) {
        foreach ($wf in Get-ChildItem -File $WalDir -Filter "*.jsonl") {
            Copy-Item -Force $wf.FullName (Join-Path $WalOut $wf.Name)
        }
    }

    # 5. 元数据与无 BOM SHA-256 强制校验清单
    $MetaJson = @{
        version = "2.0.1"
        mode = $ResolvedMode
        dbName = $DbName
        compressedSql = [bool]$Compress
        envRedacted = (Test-Path (Join-Path $RunDir ".env.redacted"))
        createdAt = (Get-Date).ToUniversalTime().ToString("o")
    } | ConvertTo-Json -Depth 4
    [System.IO.File]::WriteAllText((Join-Path $RunDir "snapshot_meta.json"), $MetaJson, $Utf8NoBom)

    $ManifestPath = Join-Path $RunDir "MANIFEST_SHA256.txt"
    $ManifestLines = New-Object System.Collections.Generic.List[string]
    Get-ChildItem -Recurse -File $RunDir | Where-Object { $_.Name -ne "MANIFEST_SHA256.txt" } | Sort-Object FullName | ForEach-Object {
        $hash = (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLowerInvariant()
        $relPath = $_.FullName.Substring($RunDir.Length + 1).Replace("\", "/")
        $ManifestLines.Add("$hash  $relPath")
    }
    [System.IO.File]::WriteAllLines($ManifestPath, $ManifestLines, $Utf8NoBom)

    $BackupSucceeded = $true
    Write-Host "SNAPSHOT_DIR=$RunDir"
    Write-Host "[BACKUP] Snapshot succeeded ($($ManifestLines.Count) files hashed). Manifest: $ManifestPath"
    exit 0
} finally {
    if (-not $BackupSucceeded -and (Test-Path $RunDir)) {
        # 仅清理本次运行新建的独占子目录，绝不触碰调用方已有父目录！
        Remove-Item -Recurse -Force $RunDir -ErrorAction SilentlyContinue
    }
}

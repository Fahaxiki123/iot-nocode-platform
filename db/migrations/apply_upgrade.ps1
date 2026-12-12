#Requires -Version 5.1
<#
.SYNOPSIS
    In-place v1.2 -> v2.0.2 PostgreSQL 16 upgrade helper (Windows PowerShell 5.1).
.DESCRIPTION
    Loads role passwords from .env (or explicit env vars), executes
    db/migrations/migrate_v1_2_to_v2.sql with ON_ERROR_STOP=1 against either
    native PG16 (127.0.0.1:15432) or Docker container postgres-db, and verifies
    iot_schema_meta(schema_version='2.0.2', init_complete=true).
#>
param(
    [Alias("PgHost")][string]$DbHost = $(if ($env:DB_HOST) { $env:DB_HOST } else { "127.0.0.1" }),
    [Alias("PgPort")][int]$DbPort = $(if ($env:DB_PORT) { [int]$env:DB_PORT } else { 15432 }),
    [string]$DbName = $(if ($env:POSTGRES_DB) { $env:POSTGRES_DB } else { "iot_platform" }),
    [string]$SuperUser = $(if ($env:POSTGRES_SUPERUSER) { $env:POSTGRES_SUPERUSER } elseif ($env:POSTGRES_USER) { $env:POSTGRES_USER } else { "postgres" }),
    [string]$PsqlPath = "",
    [switch]$UseDocker,
    [string]$DockerContainer = "iot-postgres-db"
)

$ErrorActionPreference = "Stop"
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = Resolve-Path (Join-Path $ScriptDir "..\..")
$MigrationSql = Join-Path $ScriptDir "migrate_v1_2_to_v2.sql"
$EnvFile = Join-Path $RepoRoot ".env"

# Load .env if present (without overriding explicitly set process env vars)
if (Test-Path $EnvFile) {
    foreach ($line in (Get-Content -Path $EnvFile -Encoding UTF8)) {
        $trim = $line.Trim()
        if (-not $trim -or $trim.StartsWith("#")) { continue }
        $idx = $trim.IndexOf("=")
        if ($idx -gt 0) {
            $k = $trim.Substring(0, $idx).Trim()
            $v = $trim.Substring($idx + 1).Trim().Trim('"').Trim("'")
            if (-not [Environment]::GetEnvironmentVariable($k, "Process")) {
                [Environment]::SetEnvironmentVariable($k, $v, "Process")
            }
        }
    }
}

$appEnv = if ($env:APP_ENV) { $env:APP_ENV } else { "development" }
$migPwd = if ($env:IOT_MIGRATOR_DB_PASSWORD) { $env:IOT_MIGRATOR_DB_PASSWORD } elseif ($env:IOT_MIGRATOR_PASSWORD) { $env:IOT_MIGRATOR_PASSWORD } else { "" }
$ingPwd = if ($env:IOT_INGESTOR_DB_PASSWORD) { $env:IOT_INGESTOR_DB_PASSWORD } elseif ($env:IOT_INGESTOR_PASSWORD) { $env:IOT_INGESTOR_PASSWORD } else { "" }
$appPwd = if ($env:IOT_APP_DB_PASSWORD)      { $env:IOT_APP_DB_PASSWORD }      elseif ($env:IOT_APP_PASSWORD)      { $env:IOT_APP_PASSWORD }      else { "" }
$nbPwd  = if ($env:NOCOBASE_DB_PASSWORD)     { $env:NOCOBASE_DB_PASSWORD }     elseif ($env:NOCOBASE_PASSWORD)     { $env:NOCOBASE_PASSWORD }     else { "" }

if ($appEnv -eq "production") {
    $weak = @("", "iot_migrator_2026", "iot_ingestor_2026", "iot_app_2026", "nocobase_2026", "change_me", "changeme")
    if (($weak -contains $migPwd) -or ($weak -contains $ingPwd) -or ($weak -contains $appPwd) -or ($weak -contains $nbPwd)) {
        throw "APP_ENV=production requires non-default IOT_MIGRATOR_DB_PASSWORD, IOT_INGESTOR_DB_PASSWORD, IOT_APP_DB_PASSWORD, and NOCOBASE_DB_PASSWORD."
    }
}
# Never reset a role to a demo password when the caller omitted it.
if ($migPwd) { $env:IOT_MIGRATOR_DB_PASSWORD=$migPwd }
if ($ingPwd) { $env:IOT_INGESTOR_DB_PASSWORD=$ingPwd }
if ($appPwd) { $env:IOT_APP_DB_PASSWORD=$appPwd }
if ($nbPwd)  { $env:NOCOBASE_DB_PASSWORD=$nbPwd }
if (-not $PSBoundParameters.ContainsKey('DbName') -and $env:POSTGRES_DB) { $DbName=$env:POSTGRES_DB }
if (-not $PSBoundParameters.ContainsKey('SuperUser') -and $env:POSTGRES_SUPERUSER) { $SuperUser=$env:POSTGRES_SUPERUSER }
Write-Host "[upgrade] Applying $MigrationSql to $DbName ..."
if ($UseDocker) {
    $passEnv = @()
    foreach ($name in @('IOT_MIGRATOR_DB_PASSWORD','IOT_INGESTOR_DB_PASSWORD','IOT_APP_DB_PASSWORD','NOCOBASE_DB_PASSWORD')) {
        if ([Environment]::GetEnvironmentVariable($name)) { $passEnv += @('-e',$name) }
    }
    & docker exec @passEnv $DockerContainer psql -X -v ON_ERROR_STOP=1 -U $SuperUser -d $DbName -f /opt/iot-db/migrations/migrate_v1_2_to_v2.sql
    if ($LASTEXITCODE -ne 0) { throw "Docker migration failed with exit code $LASTEXITCODE" }
    $ver = docker exec $DockerContainer psql -X -U $SuperUser -d $DbName -t -A -c "SELECT schema_version || '|' || init_complete FROM public.iot_schema_meta WHERE id = 1;"
} else {
    if (-not $PsqlPath) {
        $cmd = Get-Command psql.exe -ErrorAction SilentlyContinue
        if ($cmd) { $PsqlPath = $cmd.Source } else { $PsqlPath = 'D:\Tools\pgsql16\bin\psql.exe' }
    }
    if (-not (Test-Path -LiteralPath $PsqlPath)) { throw "psql.exe not found at $PsqlPath" }
    $env:PGCLIENTENCODING = "UTF8"
    & $PsqlPath -X -h $DbHost -p $DbPort -U $SuperUser -d $DbName -v ON_ERROR_STOP=1 -f $MigrationSql
    if ($LASTEXITCODE -ne 0) { throw "Native PG16 migration failed with exit code $LASTEXITCODE" }
    $ver = & $PsqlPath -h $DbHost -p $DbPort -U $SuperUser -d $DbName -t -A -c "SELECT schema_version || '|' || init_complete FROM public.iot_schema_meta WHERE id = 1;"
}

$ver = "$ver".Trim()
if ($ver -ne "2.0.2|true" -and $ver -ne "2.0.2|t") {
    throw "Upgrade verification failed: expected '2.0.2|true', got '$ver'"
}
Write-Host "[upgrade] SUCCESS: $DbName upgraded cleanly to schema_version=2.0.2 (init_complete=true)."

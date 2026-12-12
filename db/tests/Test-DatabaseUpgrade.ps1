#Requires -Version 5.1
<#
.SYNOPSIS
    Reproduce clean and intermediate PostgreSQL migrations in a throwaway PG16 cluster.
    Requires the local v1.2 and v2.0.1 Git objects. Does not use .env or an external DB.
#>
param(
    [string]$PgBin = "D:\Tools\pgsql16\bin",
    [switch]$WithGatewayTests,
    [string]$GoExe = "go.exe"
)

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '../..')).Path
$root = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
$work = Join-Path $root ('iot-upgrade-' + [Guid]::NewGuid().ToString('N'))
$cluster = Join-Path $work 'cluster'
$started = $false
$vars = @('PGHOST','PGHOSTADDR','PGPORT','PGUSER','PGDATABASE','PGPASSWORD','PGOPTIONS','PGCLIENTENCODING',
    'PGSERVICE','PGSSLMODE','IOT_APP_DB_PASSWORD','IOT_MIGRATOR_DB_PASSWORD','IOT_INGESTOR_DB_PASSWORD','NOCOBASE_DB_PASSWORD',
    'IOT_TEST_PG_URL','IOT_APP_PASSWORD','IOT_MIGRATOR_PASSWORD','IOT_INGESTOR_PASSWORD')
$initial = @{}
foreach ($k in $vars) {
    $initial[$k] = [Environment]::GetEnvironmentVariable($k,'Process')
    Remove-Item -LiteralPath "Env:$k" -ErrorAction SilentlyContinue
}

function Invoke-Phase1Psql([string[]]$Arguments) {
    $out = & (Join-Path $PgBin 'psql.exe') -X -qAt -v ON_ERROR_STOP=1 @Arguments
    if ($LASTEXITCODE -ne 0) { throw "Failed PostgreSQL upgrade fixture in $env:PGDATABASE" }
    return $out
}

try {
    New-Item -ItemType Directory -Path $work | Out-Null
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    foreach ($rev in 'a046aa5','f7401a9') {
        $archive = Join-Path $work "$rev.zip"
        & git -C $repo archive --format=zip --output=$archive $rev db
        if ($LASTEXITCODE -ne 0) { throw "Missing Git fixture $rev" }
        [IO.Compression.ZipFile]::ExtractToDirectory($archive, (Join-Path $work $rev))
    }
    # v1.2's demo generator calls ROUND(double precision, integer) on 3 lines.
    # Correct only those demo expressions. Legacy schema and migration remain verbatim.
    $fixture = Join-Path $work 'a046aa5/db/init/04_seed_demo.sql'
    $source = [IO.File]::ReadAllText($fixture)
    $patched = $source -replace '(ROUND\(\(.+?\))\, ([23])\)::DOUBLE PRECISION','$1::NUMERIC, $2)::DOUBLE PRECISION'
    [IO.File]::WriteAllText($fixture,$patched)
    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback,0)
    $listener.Start()
    $env:PGPORT = [string]$listener.LocalEndpoint.Port
    $listener.Stop()
    $env:PGUSER='postgres'
    $env:PGDATABASE='postgres'
    $env:PGHOST='127.0.0.1'
    $env:PGCLIENTENCODING='UTF8'
    $env:PGOPTIONS='-c client_min_messages=warning'
    $env:PGPASSWORD=[Guid]::NewGuid().ToString('N')
    $pf = Join-Path $work 'admin.pw'
    [IO.File]::WriteAllText($pf,$env:PGPASSWORD)
    & (Join-Path $PgBin 'initdb.exe') -D $cluster -U postgres --auth=scram-sha-256 --encoding=UTF8 --locale=C --pwfile=$pf | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'initdb failed' }
    $log = Join-Path $work 'server.log'
    $proc = Start-Process -FilePath (Join-Path $PgBin 'pg_ctl.exe') -WindowStyle Hidden -PassThru -ArgumentList @(
        '-D', ('"' + $cluster + '"'), '-l', ('"' + $log + '"'), '-o', ('"-p ' + $env:PGPORT + ' -h 127.0.0.1"'), '-w', 'start')
    $proc.WaitForExit()
    if ($proc.ExitCode -ne 0) { throw 'Unable to bind dedicated cluster' }
    $started = $true
    $actual = Invoke-Phase1Psql @('-c','SHOW data_directory')
    if ([IO.Path]::GetFullPath($actual) -ne $cluster) { throw 'Unexpected PostgreSQL data directory' }
    Invoke-Phase1Psql @('-c','SELECT version()')
    Write-Output 'v1.2 fixture adjustment: cast 3 ROUND arguments in the demo generator only.'
    foreach ($test in 'native201','legacy201','direct12') {
        $env:PGDATABASE='postgres'
        Invoke-Phase1Psql @('-c',"CREATE DATABASE $test") | Out-Null
        $env:PGDATABASE=$test
        $rev = if ($test -eq 'native201') { 'f7401a9' } else { 'a046aa5' }
        foreach ($f in (Get-ChildItem (Join-Path $work "$rev/db/init") -Filter '*.sql' | Sort-Object Name)) {
            Invoke-Phase1Psql @('-f',$f.FullName) | Out-Null
        }
        if ($test -ne 'native201') {
            Invoke-Phase1Psql @('-c',"INSERT INTO users(account,display_name,role,password_hash) VALUES('legacy_extra','Legacy','viewer','not_a_hash')") | Out-Null
        }
        if ($test -eq 'legacy201') {
            Invoke-Phase1Psql @('-f',(Join-Path $work 'f7401a9/db/migrations/migrate_v1_2_to_v2.sql')) | Out-Null
        }
        Invoke-Phase1Psql @('-c',"SELECT nocode_create_business_table('biz_before','before'); SELECT nocode_add_or_update_column('biz_before','height','Height','number','m',1); INSERT INTO biz_before(device_addr,site_id,height) VALUES ('0x0101',1,3.25);") | Out-Null
        $version = Join-Path $repo 'db/migrations/migrate_v1_2_to_v2.sql'
        Invoke-Phase1Psql @('-f',$version) | Out-Null
        Invoke-Phase1Psql @('-f',$version) | Out-Null
        Write-Output "[$test] table|uid|rls|force_rls|legacy_can_write"
        Invoke-Phase1Psql @('-f',(Join-Path $PSScriptRoot 'verify_upgrade.sql')) | Where-Object { $_ -match '^(biz_|telemetry_records_)' }
        Write-Output "PASS $test (two upgrade passes, data, scoped read/write, legacy read-only, future partitions)"
    }
    if ($WithGatewayTests) {
        $env:PGDATABASE='postgres'
        $env:IOT_TEST_PG_URL="postgres://postgres:$($env:PGPASSWORD)@127.0.0.1:$($env:PGPORT)/postgres"
        Push-Location -LiteralPath (Join-Path $repo 'iot-gateway')
        try {
            & $GoExe version
            & $GoExe test -race -v -count=1 ./internal/storage
            if ($LASTEXITCODE -ne 0) { throw 'Storage integration or race tests failed' }
            & $GoExe vet ./internal/storage
            if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
        } finally { Pop-Location }
    }
} finally {
    $stopped = -not $started
    if ($started) {
        & (Join-Path $PgBin 'pg_ctl.exe') -D $cluster -m fast -w stop | Out-Null
        $stopped = $LASTEXITCODE -eq 0
    }
    foreach ($k in $vars) {
        if ($null -eq $initial[$k]) { Remove-Item -LiteralPath "Env:$k" -ErrorAction SilentlyContinue }
        else { [Environment]::SetEnvironmentVariable($k,$initial[$k],'Process') }
    }
    if ($stopped -and (Test-Path -LiteralPath $work)) {
        $resolved = (Resolve-Path -LiteralPath $work).Path
        if ([IO.Path]::GetDirectoryName($resolved) -ne $root.TrimEnd('\') -or [IO.Path]::GetFileName($resolved) -notmatch '^iot-upgrade-[0-9a-f]{32}$') {
            throw 'Unexpected disposable cluster path'
        }
        Remove-Item -LiteralPath $resolved -Recurse -Force
    } elseif (-not $stopped) {
        throw "Failed to stop private test cluster in $work"
    }
}

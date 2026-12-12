-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0.2)
-- 00_roles.sql — 最小权限数据库角色参数化初始化 (支持 -v 环境变量驱动 + 开发安全回退)
--
-- 用法:
--   1. Docker Compose: `00_roles.sh` 先按 `.env` 环境变量创建/写入四角色强口令，
--      随后本脚本执行时不会覆盖 `00_roles.sh` 已写入的口令，只确保权限与默认授权完整。
--   2. 原生 psql: 可显式传入自定义口令：
--      psql -v iot_migrator_pwd=... -v iot_ingestor_pwd=... -v iot_app_pwd=... -v nocobase_pwd=... -f 00_roles.sql
--      若未传入 `-v`，则仅对尚不存在的角色使用本地开发默认口令创建，避免覆写既有口令。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

\if :{?iot_migrator_pwd}
SELECT set_config('iot.explicit_migrator_pwd', '1', false) AS _iot_variable \gset
SELECT set_config('iot.init_migrator_pwd', :'iot_migrator_pwd', false) AS _iot_variable \gset
\else
SELECT set_config('iot.explicit_migrator_pwd', '0', false) AS _iot_variable \gset
SELECT set_config('iot.init_migrator_pwd', 'iot_migrator_2026', false) AS _iot_variable \gset
\endif

\if :{?iot_ingestor_pwd}
SELECT set_config('iot.explicit_ingestor_pwd', '1', false) AS _iot_variable \gset
SELECT set_config('iot.init_ingestor_pwd', :'iot_ingestor_pwd', false) AS _iot_variable \gset
\else
SELECT set_config('iot.explicit_ingestor_pwd', '0', false) AS _iot_variable \gset
SELECT set_config('iot.init_ingestor_pwd', 'iot_ingestor_2026', false) AS _iot_variable \gset
\endif

\if :{?iot_app_pwd}
SELECT set_config('iot.explicit_app_pwd', '1', false) AS _iot_variable \gset
SELECT set_config('iot.init_app_pwd', :'iot_app_pwd', false) AS _iot_variable \gset
\else
SELECT set_config('iot.explicit_app_pwd', '0', false) AS _iot_variable \gset
SELECT set_config('iot.init_app_pwd', 'iot_app_2026', false) AS _iot_variable \gset
\endif

\if :{?nocobase_pwd}
SELECT set_config('iot.explicit_nocobase_pwd', '1', false) AS _iot_variable \gset
SELECT set_config('iot.init_nocobase_pwd', :'nocobase_pwd', false) AS _iot_variable \gset
\else
SELECT set_config('iot.explicit_nocobase_pwd', '0', false) AS _iot_variable \gset
SELECT set_config('iot.init_nocobase_pwd', 'nocobase_2026', false) AS _iot_variable \gset
\endif

DO $$
DECLARE
    v_role     TEXT;
    v_pwd      TEXT;
    v_explicit TEXT;
BEGIN
    FOREACH v_role IN ARRAY ARRAY['iot_migrator', 'iot_ingestor', 'iot_app', 'nocobase_user'] LOOP
        v_pwd := CASE v_role
            WHEN 'iot_migrator'  THEN current_setting('iot.init_migrator_pwd')
            WHEN 'iot_ingestor'  THEN current_setting('iot.init_ingestor_pwd')
            WHEN 'iot_app'       THEN current_setting('iot.init_app_pwd')
            WHEN 'nocobase_user' THEN current_setting('iot.init_nocobase_pwd')
        END;
        v_explicit := CASE v_role
            WHEN 'iot_migrator'  THEN current_setting('iot.explicit_migrator_pwd')
            WHEN 'iot_ingestor'  THEN current_setting('iot.explicit_ingestor_pwd')
            WHEN 'iot_app'       THEN current_setting('iot.explicit_app_pwd')
            WHEN 'nocobase_user' THEN current_setting('iot.explicit_nocobase_pwd')
        END;

        IF v_explicit='1' AND COALESCE(v_pwd,'')='' THEN
            RAISE EXCEPTION 'Empty role password is not allowed for %',v_role;
        END IF;
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
            EXECUTE format(
                'CREATE ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        ELSIF v_explicit = '1' THEN
            EXECUTE format(
                'ALTER ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        ELSE
            -- 角色已由 00_roles.sh 或运维预建时，保留其现有强口令，仅强制收敛属性
            EXECUTE format(
                'ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role
            );
        END IF;
    END LOOP;

    EXECUTE format(
        'GRANT CONNECT, TEMPORARY ON DATABASE %I TO iot_migrator, iot_ingestor, iot_app, nocobase_user',
        current_database()
    );
END;
$$;

-- 收紧 public schema 默认建表权限：仅允许 iot_migrator 与 nocobase_user 创建对象
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO iot_migrator, nocobase_user;
GRANT USAGE ON SCHEMA public TO iot_ingestor, iot_app;

-- NocoBase owns its own metadata. Platform business access is explicitly read-only.
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    REVOKE ALL ON TABLES FROM nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    REVOKE ALL ON SEQUENCES FROM nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    REVOKE ALL ON FUNCTIONS FROM nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO iot_app, iot_ingestor;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO iot_app, iot_ingestor;

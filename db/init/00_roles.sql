-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- 00_roles.sql — 最小权限数据库角色分离初始化 (修复复审 #3 & #16)
--
-- 角色职责分离设计:
--   1. iot_migrator  (NOSUPERUSER NOBYPASSRLS): 拥有全部平台业务表、序列、视图与
--                    SECURITY DEFINER 受控无代码 DDL / 分区维护函数，杜绝超管提权。
--   2. iot_ingestor  (NOSUPERUSER NOBYPASSRLS): 供 iot-gateway 后台 TCP/UDP 报文批量入库、
--                    WAL 断网补传回放、启动终端缓存加载与 LISTEN 热通知连接使用。
--   3. iot_app       (NOSUPERUSER NOBYPASSRLS): 供 iot-gateway HTTP/WS 业务请求连接池使用；
--                    严格受 ENABLE + FORCE ROW LEVEL SECURITY 约束，未显式设置事务级
--                    `app.current_account` 时默认为空串 ''（Deny-All 零行可见）。
--   4. nocobase_user (NOSUPERUSER NOBYPASSRLS): 供 nocobase-app (1.6.15 AGPL-3.0 社区版)
--                    连接同一主库创建其自有元数据表及访问授权业务表，彻底消除超级用户直连。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'iot_migrator') THEN
        CREATE ROLE iot_migrator WITH
            LOGIN PASSWORD 'iot_migrator_2026'
            NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    ELSE
        ALTER ROLE iot_migrator WITH
            LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'iot_ingestor') THEN
        CREATE ROLE iot_ingestor WITH
            LOGIN PASSWORD 'iot_ingestor_2026'
            NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    ELSE
        ALTER ROLE iot_ingestor WITH
            LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'iot_app') THEN
        CREATE ROLE iot_app WITH
            LOGIN PASSWORD 'iot_app_2026'
            NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    ELSE
        ALTER ROLE iot_app WITH
            LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;

    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'nocobase_user') THEN
        CREATE ROLE nocobase_user WITH
            LOGIN PASSWORD 'nocobase_2026'
            NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    ELSE
        ALTER ROLE nocobase_user WITH
            LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
    END IF;

    EXECUTE format(
        'GRANT CONNECT, TEMPORARY ON DATABASE %I TO iot_migrator, iot_ingestor, iot_app, nocobase_user',
        current_database()
    );
END;
$$;

-- 收紧 public schema 默认建表权限：仅允许 iot_migrator 与 nocobase_user 创建对象，
-- iot_app 与 iot_ingestor 禁止直接执行裸 CREATE/ALTER DDL（只能调用白名单桥接函数）
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO iot_migrator, nocobase_user;
GRANT USAGE ON SCHEMA public TO iot_ingestor, iot_app;

-- 配置 iot_migrator 后续创建表、分区表、序列与函数的默认最小授权
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO iot_app, iot_ingestor, nocobase_user;

ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO iot_app, iot_ingestor, nocobase_user;

ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT EXECUTE ON FUNCTIONS TO iot_app, iot_ingestor, nocobase_user;

#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V1.2 Section 2.1 & 6.2)
# 云服务器（阿里云 / 腾讯云 Linux）受控网络白名单防火墙加固脚本
#
# 核心安全红线：
#   1. 报文内 2 字节 DeviceAddr 仅作设备编号，不构成加密身份认证！
#   2. 严禁将无鉴权明文接入与控制端口 TCP/UDP 9100 直接对全公网 0.0.0.0/0 开放！
#   3. 注意：Docker 端口映射会绕过常规 iptables INPUT 链，必须同时写入 DOCKER-USER 链
#      并配合云厂商安全组（Security Group）双重限制可信源 CIDR！
# ==============================================================================
set -euo pipefail

INGRESS_PORT="${GATEWAY_INGRESS_PORT:-9100}"
WEB_HTTPS_PORT="${WEB_HTTPS_PORT:-8443}"
WEB_HTTP_PORT="${WEB_HTTP_PORT:-8080}"

# 请替换为真实的 4G 物联网卡专网 APN 出口网段、站点固定公网 IP 或 WireGuard/IPsec 专网网段
# 多个 CIDR 用空格或逗号分隔
RAW_ALLOWED_CIDRS="${ALLOWED_CIDRS:-127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16}"
IFS=', ' read -r -a CIDR_LIST <<< "${RAW_ALLOWED_CIDRS}"

echo "[SECURITY] Applying V1.2 controlled-network allowlist for TCP/UDP port ${INGRESS_PORT}..."
echo "[SECURITY] Allowed CIDRs: ${CIDR_LIST[*]}"

for cidr in "${CIDR_LIST[@]}"; do
  if [[ "$cidr" == "0.0.0.0/0" || "$cidr" == "::/0" ]]; then
    echo "[FATAL] 0.0.0.0/0 or ::/0 detected in ALLOWED_CIDRS!"
    echo "[FATAL] V1.2 Section 2.1 strictly forbids exposing unauthenticated port ${INGRESS_PORT} to the unrestricted public internet."
    exit 1
  fi
done

if [[ "${EUID}" -ne 0 ]]; then
  echo "[WARN] Not running as root — printing dry-run iptables / DOCKER-USER commands:"
  RUN_CMD="echo [DRY-RUN]"
else
  RUN_CMD=""
fi

# 确保 DOCKER-USER 链存在（Docker 启动后自动创建，提前兼容）
$RUN_CMD iptables -N DOCKER-USER 2>/dev/null || true

# 清理此前针对 INGRESS_PORT 的旧规则（幂等可重入）
if [[ "${EUID}" -eq 0 ]]; then
  iptables -S DOCKER-USER | grep -- "--dport ${INGRESS_PORT}" | sed 's/^-A /-D /' | while read -r rule; do
    iptables $rule || true
  done
fi

# 1. 允许已建立连接返回流量
$RUN_CMD iptables -I DOCKER-USER -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN

# 2. 按白名单逐条放行受控网络访问 TCP/UDP 9100
for cidr in "${CIDR_LIST[@]}"; do
  [[ -z "$cidr" ]] && continue
  $RUN_CMD iptables -A DOCKER-USER -p tcp -s "${cidr}" --dport "${INGRESS_PORT}" -j RETURN
  $RUN_CMD iptables -A DOCKER-USER -p udp -s "${cidr}" --dport "${INGRESS_PORT}" -j RETURN
done

# 3. 拒绝其他一切公网来源访问 TCP/UDP 9100，并禁止外部直连 5432 / 8090 / 13000
$RUN_CMD iptables -A DOCKER-USER -p tcp --dport "${INGRESS_PORT}" -j DROP
$RUN_CMD iptables -A DOCKER-USER -p udp --dport "${INGRESS_PORT}" -j DROP
$RUN_CMD iptables -A DOCKER-USER -p tcp ! -s 127.0.0.0/8 --dport 5432 -j DROP
$RUN_CMD iptables -A DOCKER-USER -p tcp ! -s 127.0.0.0/8 --dport 8090 -j DROP
$RUN_CMD iptables -A DOCKER-USER -p tcp ! -s 127.0.0.0/8 --dport 13000 -j DROP
$RUN_CMD iptables -A DOCKER-USER -j RETURN

echo "[SECURITY] Firewall rules applied. Verify cloud provider Security Group also restricts TCP/UDP ${INGRESS_PORT} to: ${CIDR_LIST[*]}"

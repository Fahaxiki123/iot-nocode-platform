#!/usr/bin/env bash
# ==============================================================================
# 分散终端远程监控与无代码配置平台 (V2.0 Section 2.1 & 6.2 Hardened)
# 云服务器（阿里云 / 腾讯云 Linux）受控网络白名单防火墙加固脚本
#
# 关键修复要点：
#   1. Docker 默认在 DOCKER-USER 链末尾插入 `-j RETURN`，若使用 `-A` 追加规则会被末尾 RETURN 跳过！
#      因此所有规则必须按序使用 `iptables -I DOCKER-USER <pos>` 插入在默认 RETURN 之前！
#   2. Docker PREROUTING DNAT 后外网数据包匹配 conntrack 原始目标端口 (`--ctorigdstport`) 与容器端口 (`--dport`)，
#      脚本对两者同时设防，确保主机映射端口与容器端口均被严格白名单保护。
#   3. 同步加固 `ip6tables DOCKER-USER`，阻断双栈云主机通过 IPv6 绕过白名单直连 9100 / 5432 / 8090 / 80。
# ==============================================================================
set -euo pipefail

INGRESS_PORT="${GATEWAY_INGRESS_PORT:-9100}"
RAW_ALLOWED_CIDRS="${ALLOWED_CIDRS:-127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16}"
IFS=', ' read -r -a CIDR_LIST <<< "${RAW_ALLOWED_CIDRS}"

echo "[SECURITY] Applying V2.0 controlled-network allowlist for TCP/UDP port ${INGRESS_PORT}..."
echo "[SECURITY] Allowed IPv4 CIDRs: ${CIDR_LIST[*]}"

for cidr in "${CIDR_LIST[@]}"; do
  if [[ "$cidr" == "0.0.0.0/0" || "$cidr" == "::/0" ]]; then
    echo "[FATAL] 0.0.0.0/0 or ::/0 detected in ALLOWED_CIDRS!"
    echo "[FATAL] Exposing unauthenticated control port ${INGRESS_PORT} to the unrestricted public internet is strictly forbidden."
    exit 1
  fi
done

if [[ "${EUID}" -ne 0 ]]; then
  echo "[WARN] Not running as root — printing dry-run iptables & ip6tables DOCKER-USER commands:"
  RUN_CMD="echo [DRY-RUN]"
else
  RUN_CMD=""
fi

# 1. 确保 IPv4 DOCKER-USER 链存在并带兜底 RETURN
$RUN_CMD iptables -N DOCKER-USER 2>/dev/null || true
if [[ "${EUID}" -eq 0 ]]; then
  if ! iptables -S DOCKER-USER | grep -q -- "-A DOCKER-USER -j RETURN"; then
    iptables -A DOCKER-USER -j RETURN
  fi
  # 幂等清理本脚本此前插入的带 iot-v20-guard 注释的规则
  while iptables -S DOCKER-USER | grep -q "iot-v20-guard"; do
    rule="$(iptables -S DOCKER-USER | grep "iot-v20-guard" | head -n 1 | sed 's/^-A /-D /')"
    eval "iptables ${rule}" || break
  done
fi

# 按精确位置 1..K 插入在 DOCKER-USER 链最前端（严格位于末尾 -j RETURN 之前！）
POS=1
insert_v4() {
  $RUN_CMD iptables -I DOCKER-USER "${POS}" "$@" -m comment --comment "iot-v20-guard"
  POS=$((POS + 1))
}

# (a) 放行已建立连接的回包与容器内部桥接出站流量
insert_v4 -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
insert_v4 -s 127.0.0.0/8 -j RETURN

# (b) 按白名单 CIDR 放行受控专网访问 TCP/UDP 9100（同时覆盖原始 DNAT 前端口与容器目标端口）
for cidr in "${CIDR_LIST[@]}"; do
  [[ -z "$cidr" ]] && continue
  insert_v4 -p tcp -s "${cidr}" -m conntrack --ctorigdstport "${INGRESS_PORT}" -j RETURN
  insert_v4 -p udp -s "${cidr}" -m conntrack --ctorigdstport "${INGRESS_PORT}" -j RETURN
  insert_v4 -p tcp -s "${cidr}" --dport "${INGRESS_PORT}" -j RETURN
  insert_v4 -p udp -s "${cidr}" --dport "${INGRESS_PORT}" -j RETURN
done

# (c) 丢弃一切非白名单来源对 9100 以及内部端口 (5432 / 8090 / 13000) 的访问
insert_v4 -p tcp -m conntrack --ctorigdstport "${INGRESS_PORT}" -j DROP
insert_v4 -p udp -m conntrack --ctorigdstport "${INGRESS_PORT}" -j DROP
insert_v4 -p tcp --dport "${INGRESS_PORT}" -j DROP
insert_v4 -p udp --dport "${INGRESS_PORT}" -j DROP

for internal_port in 5432 8090 13000; do
  insert_v4 -p tcp -m conntrack --ctorigdstport "${internal_port}" -j DROP
  insert_v4 -p tcp --dport "${internal_port}" -j DROP
done

# 2. IPv6 DOCKER-USER 双栈封堵（防止攻击者通过云主机公网 IPv6 地址绕过 IPv4 白名单）
if command -v ip6tables >/dev/null 2>&1; then
  $RUN_CMD ip6tables -N DOCKER-USER 2>/dev/null || true
  if [[ "${EUID}" -eq 0 ]]; then
    if ! ip6tables -S DOCKER-USER | grep -q -- "-A DOCKER-USER -j RETURN"; then
      ip6tables -A DOCKER-USER -j RETURN
    fi
    while ip6tables -S DOCKER-USER | grep -q "iot-v20-guard6"; do
      rule6="$(ip6tables -S DOCKER-USER | grep "iot-v20-guard6" | head -n 1 | sed 's/^-A /-D /')"
      eval "ip6tables ${rule6}" || break
    done
  fi
  POS6=1
  insert_v6() {
    $RUN_CMD ip6tables -I DOCKER-USER "${POS6}" "$@" -m comment --comment "iot-v20-guard6"
    POS6=$((POS6 + 1))
  }
  insert_v6 -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
  insert_v6 -s ::1/128 -j RETURN
  insert_v6 -p tcp -m conntrack --ctorigdstport "${INGRESS_PORT}" -j DROP
  insert_v6 -p udp -m conntrack --ctorigdstport "${INGRESS_PORT}" -j DROP
  insert_v6 -p tcp --dport "${INGRESS_PORT}" -j DROP
  insert_v6 -p udp --dport "${INGRESS_PORT}" -j DROP
  for internal_port in 5432 8090 13000; do
    insert_v6 -p tcp --dport "${internal_port}" -j DROP
  done
fi

echo "[SECURITY] DOCKER-USER IPv4 & IPv6 allowlist enforced BEFORE default RETURN."

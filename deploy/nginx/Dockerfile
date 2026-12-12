FROM nginx:1.28-alpine
RUN apk add --no-cache openssl
COPY nginx.conf /etc/nginx/nginx.conf
COPY --chmod=755 ensure_tls_cert.sh /docker-entrypoint.d/15-ensure-tls-cert.sh

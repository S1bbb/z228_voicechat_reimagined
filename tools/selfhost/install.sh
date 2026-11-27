#!/usr/bin/env bash
set -euo pipefail
umask 077

stage=$1
bin=/usr/local/bin/z228
unit=/etc/systemd/system/z228.service
env=/etc/z228-selfhost.env
data=/var/lib/z228

fail() { printf '%s\n' "$1" >&2; exit 1; }

[[ $(id -u) == 0 ]] || fail 'Для установки нужны root или права sudo.'
[[ $(< /proc/1/comm) == systemd ]] || fail 'На VPS должен работать systemd.'
exec 9>/run/lock/z228-selfhost.lock
flock -n 9 || fail 'На VPS уже выполняется установка z228. Повторите позже.'

if cmp -s "$stage/z228.service" "$unit" && [[ -x "$bin" && -f "$env" ]]; then
    systemctl enable --now z228.service 9>&- >&2
else
    state=$(systemctl show -p LoadState --value z228.service)
    [[ $state == not-found && ! -e "$bin" && ! -L "$bin" && ! -e "$unit" && ! -L "$unit" && \
       ! -e "$env" && ! -L "$env" && ! -e "$data" && ! -e /var/lib/private/z228 ]] ||
        fail 'На VPS уже есть другая установка z228. Укажите другой VPS.'

    # До регистрации сервиса можно откатить только что созданные файлы.
    trap 'rm -f -- "$bin" "$unit" "$env"' EXIT
    trap 'exit 1' HUP INT TERM
    access=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    admin=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    printf 'SERVER_PASSWORD=%s\nADMIN_PASSWORD=%s\n' "$access" "$admin" > "$env"
    install -m 755 "$stage/z228" "$bin"
    install -m 644 "$stage/z228.service" "$unit"
    systemctl daemon-reload >&2
    trap - EXIT HUP INT TERM
    systemctl enable --now z228.service 9>&- >&2
fi

for ((i = 0; i < 15; i++)); do
    if systemctl is-active --quiet z228.service && [[ -s "$data/selfsigned.crt" ]] &&
        timeout 1 bash -c '</dev/tcp/127.0.0.1/3443' 2>/dev/null; then
        cat "$env" "$data/selfsigned.crt"
        exit 0
    fi
    sleep 1
done
fail 'z228 не запустился. Проверьте, свободны ли TCP 3443 и TCP/UDP 50000, затем повторите установку.'

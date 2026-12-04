#!/bin/bash
# SPDX-License-Identifier: AGPL-3.0-only
#
# Captures what a stock nginx with no site and server_tokens off answers
# for a missing page; each answer is written to /out/<name>.raw. Runs
# inside the official image, see README.md.
rm -f /etc/nginx/conf.d/default.conf
printf 'server { listen 80 default_server; server_tokens off; root /nonexistent; }\n' >/etc/nginx/conf.d/x.conf
nginx 2>/dev/null
sleep 1
# send NAME REQUEST: the request as printf format; reads for 2 s, or until
# nginx closes the connection.
send() {
	local t0 t1
	exec 3<>/dev/tcp/127.0.0.1/80
	t0=$(date +%s%N)
	printf "$2" >&3
	timeout 2 cat <&3 >"/out/$1.raw"
	t1=$(date +%s%N)
	exec 3<&-
	echo "$1: $(((t1 - t0) / 1000000)) ms, $(wc -c <"/out/$1.raw") bytes"
}
send get 'GET /x HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n'
send head 'HEAD /x HTTP/1.1\r\nHost: probe\r\nConnection: close\r\n\r\n'
send post 'POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 3\r\nConnection: close\r\n\r\nabc'
send expect 'POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 10\r\nExpect: 100-continue\r\n\r\n'
send http10 'GET /x HTTP/1.0\r\n\r\n'
send nobody 'POST /x HTTP/1.1\r\nHost: probe\r\nContent-Length: 100\r\n\r\n'
send chunked 'POST /x HTTP/1.1\r\nHost: probe\r\nTransfer-Encoding: chunked\r\n\r\n'
send keepalive 'GET /x HTTP/1.1\r\nHost: probe\r\n\r\n'

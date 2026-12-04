# Captured nginx answers

`nginx-*.raw` are the answers of a real nginx to requests for a missing
page, the reference `TestUnenteredMatchesRealNginx` compares the gate's
`nginx` style against. Captured once, on 2026-12-04, with:

- image `nginx:stable` (nginx 1.30.5,
  `nginx@sha256:0aa2d81d65bc0cac0407e738b8f07d312c8685a84225fcb4db7bcbdd8c9bdf11`);
- its default site removed and only
  `server { listen 80 default_server; server_tokens off; root /nonexistent; }`
  configured (no site, no version in the answers);
- the requests in `capture-nginx.sh`, sent over plain TCP with bash's
  `/dev/tcp`, each answer read until nginx closed the connection or for 2 s:

```
mkdir -p out
docker run --rm -v "$PWD":/p:ro -v "$PWD/out":/out nginx:stable bash /p/capture-nginx.sh
```

The only change made to the captured bytes: the value of the one `Date`
line is replaced with `*`
(`sed -E 's/^Date: [A-Za-z]{3}, [0-9]{2} [A-Za-z]{3} [0-9]{4} [0-9:]{8} GMT\r$/Date: *\r/'`).

| file | request |
|---|---|
| `nginx-get.raw` | `GET /x HTTP/1.1`, `Connection: close` |
| `nginx-head.raw` | `HEAD /x HTTP/1.1`, `Connection: close` |
| `nginx-post.raw` | `POST /x HTTP/1.1`, `Content-Length: 3`, body `abc`, `Connection: close` |
| `nginx-expect.raw` | `POST /x HTTP/1.1`, `Content-Length: 10`, `Expect: 100-continue`, no body sent |
| `nginx-http10.raw` | `GET /x HTTP/1.0` |
| `nginx-nobody.raw` | `POST /x HTTP/1.1`, `Content-Length: 100`, no body sent |
| `nginx-chunked.raw` | `POST /x HTTP/1.1`, `Transfer-Encoding: chunked`, no chunk sent |

nginx answered every one within 2 ms of the request (time to the first
byte), the three without a body included, and never sent
`HTTP/1.1 100 Continue`. Where it keeps the connection
(`Connection: keep-alive`), the gate closes it instead and says
`Connection: close`; the test states that difference.

# meka

A from-scratch HTTP/1.1 server written in Go without using `net/http`.

## Current state: Phase 2

- Strict HTTP/1.1 request-line and header parsing.
- Case-insensitive header names with duplicate values preserved.
- `Content-Length` and `Transfer-Encoding: chunked` request bodies.
- Request smuggling defenses: conflicting lengths, `Transfer-Encoding` plus
  `Content-Length`, unsupported transfer codings, and malformed chunk framing
  are rejected.
- Persistent connections with `Connection: close` support.
- Request routing by method and exact path, with query-parameter decoding.
- Response serialization with byte-accurate `Content-Length`.
- `HEAD` support wherever `GET` is registered, with the body suppressed.
- Bounded request-line, header, body, chunk-line, and trailer sizes.

## Run

```bash
go run ./cmd/server
```

The server listens on `http://localhost:8080`.

## Routes

| Method | Path | Response |
| --- | --- | --- |
| `GET` | `/hello` | `200` with `Hello World` |
| `HEAD` | `/hello` | `200`, same headers as `GET`, no body |
| `DELETE` | `/hello` | `204 No Content` |
| `GET` | `/greet?name=Sam` | `200` with `Hello, Sam!` (defaults to `World`) |
| `HEAD` | `/greet?...` | `200`, same headers as `GET`, no body |
| `POST` | `/echo` | `200`, echoes the request body |
| `PUT` | `/echo` | `200`, echoes the request body |

`/echo` preserves the request `Content-Type`, falling back to
`application/octet-stream`.

## Protocol behavior

- Only origin-form request targets are accepted (`/path?query`). Absolute-form,
  authority-form, and asterisk-form targets are rejected.
- Only `HTTP/1.1` is accepted; other well-formed versions return `505`.
- Request lines and header lines must end with CRLF. Bare LF and obsolete line
  folding are rejected.
- Exactly one non-empty `Host` header is required.
- Duplicate `Content-Length` values are accepted only when all values are
  identical.
- `Transfer-Encoding` is accepted only as a single final `chunked` coding.
- Chunk extensions are accepted and ignored. Trailers are validated and
  discarded; framing-related trailer fields are rejected.
- HTTP/1.1 connections are persistent by default. `Connection: close` closes
  after the response, and all parse/framing errors close the connection.
- Every response carries an explicit `Connection` header. Responses that can
  carry a body always carry a computed `Content-Length`.
- `204`, `205`, `304`, and `1xx` responses never include a body or
  `Content-Length`.
- Response header values are validated, preventing CRLF injection.

### Limits

| Resource | Default limit | Error |
| --- | --- | --- |
| Request line | 8 KiB | `414 URI Too Long` |
| Header section | 8 KiB | `431 Request Header Fields Too Large` |
| Header fields | 100 | `431 Request Header Fields Too Large` |
| Request body | 1 MiB | `413 Content Too Large` |
| Chunk-size line | 4 KiB | `400 Bad Request` |
| Trailer section | 8 KiB / 100 fields | `431 Request Header Fields Too Large` |
| Read/write timeout | 10 seconds | connection closed |

### Error responses

| Condition | Status |
| --- | --- |
| Malformed request line or header | `400 Bad Request` |
| Conflicting `Content-Length` values | `400 Bad Request` |
| `Transfer-Encoding` with `Content-Length` | `400 Bad Request` |
| Invalid chunked framing | `400 Bad Request` |
| Request body or line limit exceeded | `413` / `414` |
| Header or trailer limit exceeded | `431 Request Header Fields Too Large` |
| Unsupported transfer coding | `501 Not Implemented` |
| Unsupported HTTP version | `505 HTTP Version Not Supported` |
| Unsupported method (`PATCH`, `OPTIONS`, `TRACE`, `CONNECT`) | `501 Not Implemented` |
| Unknown path | `404 Not Found` |
| Known path, wrong method | `405 Method Not Allowed` with `Allow` |
| Handler panic | `500 Internal Server Error` |

## Test with curl

```bash
curl -v http://localhost:8080/hello
curl -i "http://localhost:8080/greet?name=Sam"
curl -i -X DELETE http://localhost:8080/hello
curl -I http://localhost:8080/hello
```

Echo a request body:

```bash
curl -i -X POST -H 'Content-Type: text/plain' --data 'hello' \
  http://localhost:8080/echo
```

Send a chunked body:

```bash
curl -i -X POST -H 'Transfer-Encoding: chunked' --data-binary 'hello' \
  http://localhost:8080/echo
```

Inspect response framing and keep-alive:

```bash
curl -sS -D - -o /dev/null http://localhost:8080/hello
```

Test error paths:

```bash
curl -i http://localhost:8080/missing
curl -i http://localhost:8080/echo
curl -i -X PATCH http://localhost:8080/hello
```

On Windows PowerShell, use `curl.exe` instead of the `curl` alias.

## Tests

```bash
go test ./...
go vet ./...
```

The test suite covers valid and malformed request lines, header validation,
duplicate and conflicting framing headers, chunked framing, all configured
limits, response serialization, routing, HEAD behavior, keep-alive, pipelined
requests, and end-to-end exchanges over `net.Pipe`.

## Layout

```text
cmd/server/        listener, connection loop, demo handlers
internal/parser/   request line, headers, framing, body decoding, limits
internal/protocol/ headers, status phrases, response serialization
internal/router/   method/path routing and error responses
```

## Current limitations

- No TLS, HTTP/2, or HTTP/3.
- Request bodies are buffered in memory, up to the configured limit.
- No streaming responses, compression, or `Date`/`Server` headers.
- No graceful shutdown, connection-count limits, or handler worker pool.
- No `100-continue` handling, proxy behavior, or absolute-form targets.
- Pipelined requests are processed sequentially; responses are never
  concurrent.

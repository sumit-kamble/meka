# meka

A from-scratch HTTP/1.1 server written in Go without using `net/http`.

## Current state: Phase 3

- Bounded concurrent connections: one goroutine per admitted connection, up to
  `MaxConnections` (1024 by default); excess connections are closed immediately.
- Explicit connection deadlines: an idle timeout while waiting for a request to
  start, a read timeout for a complete request, and a write timeout for a
  complete response.
- Graceful shutdown on `SIGINT`/`SIGTERM`: stop accepting, close idle
  connections, let active requests finish with `Connection: close`, and
  force-close remaining connections if the shutdown deadline expires.
- Connection lifecycle tracking with atomic counters for active/peak/accepted/
  rejected connections, requests served, timeouts, parse errors, and peer errors.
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

The server listens on `http://localhost:8080`. Press `Ctrl+C` (or send
`SIGTERM`) to trigger a graceful shutdown with a 10 second drain timeout.
Startup and shutdown lifecycle events are logged; per-connection diagnostics
are exposed through `server.Stats()` instead of per-request log lines.

## Routes

| Method   | Path              | Response                                       |
| -------- | ----------------- | ---------------------------------------------- |
| `GET`    | `/hello`          | `200` with `Hello World`                       |
| `HEAD`   | `/hello`          | `200`, same headers as `GET`, no body          |
| `DELETE` | `/hello`          | `204 No Content`                               |
| `GET`    | `/greet?name=Sam` | `200` with `Hello, Sam!` (defaults to `World`) |
| `HEAD`   | `/greet?...`      | `200`, same headers as `GET`, no body          |
| `POST`   | `/echo`           | `200`, echoes the request body                 |
| `PUT`    | `/echo`           | `200`, echoes the request body                 |

`/echo` preserves the request `Content-Type`, falling back to
`application/octet-stream`.

## Connection management

| Setting         | Default              | Semantics                                                                                                    |
| --------------- | -------------------- | ------------------------------------------------------------------------------------------------------------ |
| Max connections | 1024                 | Connections accepted beyond the cap are closed immediately without an HTTP response and counted as rejected. |
| Idle timeout    | 60 seconds           | Maximum wait for the next request to start, before the first request and between keep-alive requests.        |
| Read timeout    | 10 seconds           | Total time to read one complete request once its first byte arrives (request line, headers, and body).       |
| Write timeout   | 10 seconds           | Total time to write one complete response, including error responses.                                        |
| Read buffer     | 4 KiB per connection | Pooled `bufio.Reader` reused across connections.                                                             |

Behavior:

- One goroutine per admitted connection owns parsing and response writing.
  Handlers run inline in that goroutine, so handler concurrency is bounded by
  `MaxConnections`; no separate worker pool is used.
- Wait for a request start with `Peek(1)` under the idle deadline. Once the
  first byte is readable, the same buffered reader parses the request under an
  absolute read deadline, then resets the idle deadline before the next request.
- Across keep-alive idle periods shorter than `IdleTimeout`, the connection
  stays open and the deadline resets on each request.
- Timeouts close the connection silently (no `408` or `503` response) and are
  counted. Parse and framing errors still send the configured error status and
  close, as in Phase 2.
- Clean EOF, idle timeout, read timeout, write timeout, parse errors, and peer
  resets/other I/O errors are classified separately. Peer resets and half-closes
  (`CloseWrite` after sending a request) clean up the connection without leaks.
- Rejected connections are accepted and closed synchronously in the accept loop,
  so the accept loop never blocks on a slow client.
- `Shutdown(ctx)` marks the server draining, closes listeners, closes idle
  connections immediately, and waits for active requests. Connections finishing
  after draining starts receive `Connection: close` and do not start another
  request. If `ctx` expires first, all remaining connections are force-closed
  and `ctx.Err()` is returned.
- `Close()` performs an immediate hard stop without waiting for handlers.
- `Serve(ln)` returns `ErrServerClosed` after `Shutdown` or `Close`.

`Server.Stats()` returns an atomic snapshot:

| Counter               | Meaning                                                    |
| --------------------- | ---------------------------------------------------------- |
| `ActiveConnections`   | Open tracked connections (idle + active).                  |
| `PeakConnections`     | Highest `ActiveConnections` observed.                      |
| `AcceptedConnections` | Connections admitted for handling.                         |
| `RejectedConnections` | Connections closed immediately due to the cap or shutdown. |
| `RequestsServed`      | Complete responses successfully written.                   |
| `IdleTimeouts`        | Connections closed while waiting for a request start.      |
| `ReadTimeouts`        | Connections closed while reading a request.                |
| `WriteTimeouts`       | Connections closed while writing a response.               |
| `ParseErrors`         | Requests rejected with a parser error response.            |
| `PeerErrors`          | Peer resets and other unexpected network errors.           |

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

| Resource                   | Default limit      | Behavior when exceeded                |
| -------------------------- | ------------------ | ------------------------------------- |
| Request line               | 8 KiB              | `414 URI Too Long`                    |
| Header section             | 8 KiB              | `431 Request Header Fields Too Large` |
| Header fields              | 100                | `431 Request Header Fields Too Large` |
| Request body               | 1 MiB              | `413 Content Too Large`               |
| Chunk-size line            | 4 KiB              | `400 Bad Request`                     |
| Trailer section            | 8 KiB / 100 fields | `431 Request Header Fields Too Large` |
| Idle wait                  | 60 seconds         | connection closed                     |
| Request read               | 10 seconds         | connection closed                     |
| Response write             | 10 seconds         | connection closed                     |
| Concurrent connections     | 1024               | excess connections closed immediately |
| Per-connection read buffer | 4 KiB              | pooled                                |

### Error responses

| Condition                                                   | Status                                |
| ----------------------------------------------------------- | ------------------------------------- |
| Malformed request line or header                            | `400 Bad Request`                     |
| Conflicting `Content-Length` values                         | `400 Bad Request`                     |
| `Transfer-Encoding` with `Content-Length`                   | `400 Bad Request`                     |
| Invalid chunked framing                                     | `400 Bad Request`                     |
| Request body or line limit exceeded                         | `413` / `414`                         |
| Header or trailer limit exceeded                            | `431 Request Header Fields Too Large` |
| Unsupported transfer coding                                 | `501 Not Implemented`                 |
| Unsupported HTTP version                                    | `505 HTTP Version Not Supported`      |
| Unsupported method (`PATCH`, `OPTIONS`, `TRACE`, `CONNECT`) | `501 Not Implemented`                 |
| Unknown path                                                | `404 Not Found`                       |
| Known path, wrong method                                    | `405 Method Not Allowed` with `Allow` |
| Handler panic                                               | `500 Internal Server Error`           |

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
go test -race ./...   # where the cgo race runtime is available
```

Focused connection tests:

```bash
go test -run 'TestConcurrentClients|TestResourceUsage' -v ./internal/server
go test -run '^$' -bench BenchmarkKeepAlive -benchmem ./internal/server
```

The test suite covers valid and malformed request lines, header validation,
duplicate and conflicting framing headers, chunked framing, configured limits,
response serialization, routing, `HEAD`, keep-alive, pipelined requests, and
end-to-end route exchanges over real TCP.

Phase 3 lifecycle and concurrency tests cover:

- 10, 100, and 1,000 simultaneous clients with keep-alive and connection close;
- slow senders (partial headers/body) and a deterministic slow reader write
  timeout over `net.Pipe`;
- idle timeout before the first request, keep-alive idle deadline reset, and
  idle close during shutdown;
- bounded admission (excess connections closed promptly, slots released),
  oversubscribed bursts with all slots held, and recovery afterward;
- peer resets during read and write, and half-close response delivery;
- graceful shutdown waiting for active requests, timeout force-close, stopped
  acceptance, idempotency, `Close`, and `Serve` after shutdown;
- connection churn with goroutine counts returning to baseline across rounds.

### Resource usage measurements

Measured with the in-process test and benchmark harness (client and server in
the same process, Windows amd64, AMD Ryzen 3 3250U, 4 logical CPUs). Numbers
include both peers and vary between runs.

`go test ./internal/server -run '^TestResourceUsage$' -count=1 -v`:

| Clients | Peak conns | Goroutines base / during / after | Heap base / during / after (KiB) | Wave req/s | Total req/s |
| ------: | ---------: | -------------------------------- | -------------------------------- | ---------: | ----------: |
|      10 |         10 | 3 / 23 / 3                       | 177 / 278 / 234                  |       3786 |        1018 |
|     100 |        100 | 4 / 204 / 4                      | 196 / 1221 / 741                 |       3743 |        1985 |
|    1000 |       1000 | 5 / 2005 / 5                     | 305 / 10663 / 5927               |       2586 |        1144 |

- Each client establishes a keep-alive connection, completes one request, waits
  at a barrier until all N clients are connected and idle, then sends a final
  request with `Connection: close`.
- `during` goroutines are approximately `baseline + 2N` (N server connection
  goroutines plus N in-process client goroutines). After all clients close,
  goroutines return to the baseline across 10, 100, and 1,000 clients.
- Heap includes both peers. After the 1,000-client run, the residual heap
  includes the bounded `sync.Pool` of 4 KiB read buffers retained from the
  recent peak.
- `Wave req/s` is the second request across N already-open connections;
  `Total req/s` includes connection establishment and both requests per client.

`go test ./internal/server -run '^$' -bench '^BenchmarkKeepAlive$' -benchmem -count=5`:

| Benchmark              | ns/op range (5 runs) | B/op | allocs/op |
| ---------------------- | -------------------: | ---: | --------: |
| `BenchmarkKeepAlive-4` |      143846 - 252457 | 3106 |        44 |

`BenchmarkKeepAlive` is a single keep-alive connection using the raw in-process
test client; allocations include client-side parsing as well as server work.

## Layout

```text
cmd/server/        listener wiring, signal handling, demo handlers
internal/parser/   request line, headers, framing, body decoding, limits
internal/protocol/ headers, status phrases, response serialization
internal/router/   method/path routing and error responses
internal/server/   connection manager, deadlines, shutdown, stats, and
                   lifecycle/concurrency/resource tests
```

## Current limitations

- No TLS, HTTP/2, or HTTP/3.
- Request bodies are buffered in memory, up to the configured limit.
- No streaming responses, compression, or `Date`/`Server` headers.
- One goroutine per admitted connection, with no separate handler worker pool or
  request context/cancellation. `MaxConnections` bounds total goroutines and
  handler concurrency. A shutdown timeout closes the transport, but cannot
  interrupt a handler blocked in application code.
- Worst-case memory is bounded by
  `MaxConnections x (goroutine stack + 4 KiB buffer + up to MaxBodyBytes per
in-flight request + response body)`. There is no separate global byte budget.
- No per-IP limits or rate limiting. Overload and timeout rejections close the
  connection without a `408` or `503` response.
- No `100-continue` handling, proxy behavior, or absolute-form targets.
- Pipelined requests are processed sequentially; responses are never concurrent.

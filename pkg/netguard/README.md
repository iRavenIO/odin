# pkg/netguard

Keeps a request to an address a person typed (a webhook, a store, a model provider) from reaching what it must not.

| File | What it does |
|---|---|
| `netguard.go` | `Check`, `Dialer`, `PlainDialer` and the lists of addresses |
| `client.go` | `Client`: an HTTP client with these rules |

## Use

```go
if err := netguard.Check(ctx, address, false); err != nil {
	return err
}
req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
if err != nil {
	return err
}
res, err := netguard.Client(false).Do(req)
```

The second argument, `allowPrivate`, lets a private address be reached.

## Depends on

Only the standard library. Huginn, Heimdall, `internal/resources`, the mail service and the webhooks use it.

## Rules

- Loopback, link-local and cloud metadata addresses are never reached.
- Without TLS only a private address is reached.
- The dialer judges the address it connects to, so a name that resolves differently the second time is still refused.
- The client follows no redirect, uses no proxy and gives up after ten seconds. The caller bounds the body.
- The errors name no address. A `*url.Error` of `Do` does hold the URL, so unwrap it before you write it.

## Test

```sh
go test ./pkg/netguard
```

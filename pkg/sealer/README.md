# pkg/sealer

Seals and opens small secrets through the key service (the transit engine of OpenBao or Vault). No other code speaks to it, and nothing here returns a key.

| File | What it does |
|---|---|
| `sealer.go` | `Open`, `OpenWithTokenFile`, `Seal`, `Open` of a value |

## Use

```go
s, err := sealer.OpenWithTokenFile("http://127.0.0.1:8200", "dev/keyservice.token", name) // development only
if err != nil {
	return err
}
sealed, err := s.Seal(ctx, "odin-huginn-providers", secret, "huginn/provider/p1")
if err != nil {
	return err
}
plain, err := s.Open(ctx, "odin-huginn-providers", sealed, "huginn/provider/p1")
```

In a cluster, `sealer.Open(address, role, name)` signs in with the Kubernetes account of the pod.

## Depends on

`pkg/clock`, `pkg/errs`, `pkg/instance`. Odin, Heimdall, Huginn, Saga, Muninn and `pkg/settings` use it.

## Rules

- A key is named `odin-<product>-<purpose>`. It is in the installation's own mount, `<name>-transit`, and a service signs in at `auth/<name>-kubernetes`.
- The name `dev` has the mount `transit` and signs in with a token file only: `sealer.Open` refuses it.
- The last argument says where the value belongs. A value moved to another place does not open (`ErrOpen`).
- A key the service may not use gives `ErrRefused`. No answer gives `key_service_unavailable`.
- Wipe a plain value when you are done with it.

## Test

```sh
go test ./pkg/sealer
go test -tags=integration ./pkg/sealer
```

The second needs the development stack. It makes two mounts and two policies in the key service and removes them.

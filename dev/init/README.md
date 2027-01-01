# dev/init

The scripts that prepare the development stack after it starts. `dev/compose.yaml` runs them; you do not.

| File | What it does |
|---|---|
| `keyservice.sh` | Turns on the transit engine and makes what `keyservice.txt` names: the keys, a policy for each role, and a token where a product has several roles |
| `keyservice.txt` | Made from the table of products: `go test ./pkg/product -update` |
| `cache.sh` | Gives the one cache node every slot |
| `bucket.sh` | Makes the bucket `odin-dev` |
| `clickhouse.sql` | Makes the databases `odin`, `huginn`, `saga` and `vor` |

## Use

`dev/up.sh` runs the first three. To run them again:

```sh
docker compose -f dev/compose.yaml up keyservice-init cache-init rustfs-init
```

`clickhouse.sql` runs only when ClickHouse starts with an empty volume.

## Depends on

The images named in `dev/compose.yaml`.

## Rules

- Each script can run twice without harm.
- A key is named `odin-<product>-<purpose>`. A product opens its own settings and only Odin seals them. Forseti has a policy for each of its two services: `odin-forseti-effective` may open the signing key, `odin-forseti-documents` may not. So has Brokkr: `odin-brokkr-sign` may open the signing key, `odin-brokkr-library` the bundles. Bifröst has one policy, `odin-bifrost-gate`, for the service that holds its keys; the service that the outside reaches has none. Dagr has a policy for each of its two services: `odin-dagr-api` seals and opens what a schedule does, `odin-dagr-tick` only opens it; the secret of a hook is sealed by the first, which cannot open it, and opened by the second. So has Mímir: `odin-mimir-door` may open the signing key, `odin-mimir-api` may not. `odin-signed-test` belongs to no product: the tests of `pkg/signed/keeper` use it. A new key is added here and to the list in `dev/check.sh`.
- A product that takes signing keys has the key `odin-<product>-signers`. Heimdall seals with it and cannot open, and the product's role opens and cannot seal. Muninn is the first.

## Test

`dev/check.sh` checks the keys, the slots, the bucket and the databases.

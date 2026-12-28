# pkg/cache

The client of the cache (Valkey). It hides the library and works with one server or a cluster.

| File | What it does |
|---|---|
| `rights.go` | `Rights`, what an installation's user may do on a shared server |
| `cache.go` | `Open`, the interface `Client`, `Key`, `Slot`, `NewScript`, `CheckSlots`, `SetIf`, `DelIf` |
| `ifsame.lua` | The script of `SetIf` and `DelIf` |

## Use

```go
c, err := cache.Open("redis://127.0.0.1:6379", name) // name is the installation's, from pkg/instance
if err != nil {
	return err
}
defer func() { _ = c.Close() }()
err = c.Set(ctx, cache.Key("huginn", "model", "m1"), "{}", time.Minute)
```

`Open` asks the server whether it is a cluster, so the server must answer.

## Depends on

`pkg/errs`, `pkg/instance` and `go-redis`. Odin, Heimdall, Huginn, Saga, Muninn and many packages here use it.

## Rules

- A key begins with the product's name, and a product writes only under its own. The entries `odin:*` are written by Odin and read by all.
- The client puts the installation's name before every key it sends: `north:huginn:model:m1`. No other code writes it. The name `dev` has no prefix.
- A script touches only the keys in `KEYS`. A key it builds itself has no prefix.
- `Run` looks at the keys as they are sent. `huginn:catalogue` and `{huginn:catalogue}:version` then lie in two slots: use `cache.Slot("huginn:catalogue")`.
- Keys of one script must share a slot. Build them with `cache.Slot("huginn:usr_1", "spent")`. `Run` refuses others.
- A fault is `cache_unavailable`. A missing key is not a fault: `Get` answers false.
- A life of 0 keeps a value until it is deleted.
- Whoever holds a key for a while changes it with `SetIf` and `DelIf`, which look at the value and write in one step. `Expire` and `Del` would reach the entry of whoever took the key meanwhile.

## A server that installations share

Each installation has a user with the pattern `~<name>:*`, no channel (`resetchannels`) and the commands of `cache.Rights`. Nothing else is allowed:

```
+ping +info +command +client|setinfo +cluster|slots +cluster|shards +eval +evalsha +time +get +getdel +set +del +exists +type +expire +pexpire +pttl +incr +incrby +sadd +srem +smembers +scard +hget +hset +hsetnx +hmget +hgetall +hdel +hexists +hincrby +hkeys +hlen +hrandfield +zadd +zrem +zscore +zcount +zrange +zrangebyscore +zremrangebyscore
```

A script that calls another command is refused in a named installation: add the command to `cache.Rights`, here and in the chart. Never add one that gives the names of keys: `SCAN`, `KEYS`, `RANDOMKEY` and `CLUSTER GETKEYSINSLOT` do not look at the pattern.

## Test

```sh
go test ./pkg/cache
go test -tags=integration ./pkg/cache
```

The second needs the development stack. It makes two users in the cache and removes them.

Code that needs a script is tested against the development stack, since `testkit.Cache` runs no script but `cache.IfSame`.

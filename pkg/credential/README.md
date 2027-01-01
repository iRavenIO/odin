# pkg/credential

Finds out who is calling, from a token that Heimdall signed or a key that Heimdall published. It asks no service for each request.

| File | What it does |
|---|---|
| `credential.go` | `Verifier`, `Middleware`, `Caller`, `From`, `With` |
| `acting.go` | A key that names a user: the user's published record |
| `run.go` | The credential of one run of an agent or a program: `RunOf`, `RunEntry` |
| `signing.go` | The forms of a signing key, which is no credential: `SigningPublicID`, `SigningSecret`. `ReadPublished`, a user's record without a memory |

## Use

```go
v := credential.NewVerifier(credential.Config{BaseURL: base, Tenant: tenant}, c, clock.System{})
handler := v.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	who := credential.From(r.Context()) // who.Kind: anonymous, user, key, run or internal
}))
```

A product that takes a few decisions only with a token that was made for it alone holds a second verifier, for its own audience:

```go
own := credential.NewVerifier(credential.Config{BaseURL: base, Tenant: tenant, Audience: "bifrost"}, c, clock.System{})
```

Put it only before routes that must not accept a token which other products receive too. Every other route takes the ordinary verifier. A route has one of the two, never both.

## Depends on

`pkg/cache`, `pkg/clock`, `pkg/errs`, `pkg/httpx`, `pkg/ids`, `pkg/logx`. Odin, Heimdall, Huginn, Saga, Muninn, `pkg/authz` and `pkg/testkit` use it.

## Rules

- A run has a credential of its own, the kind `run`. It is a token that Heimdall signs for one run and one user, with a short list of scopes. Such a caller has no role, and a route refuses it unless its rule has `Run`. A scope may name one thing, as in `mimir.code.read:rep_1`; then only a route with `RunForOne` takes it, and the handler asks `authz.HoldsFor`.
- The credential of a run is good while Heimdall publishes the run (`RunEntry`) and the record of the user. When the run is ended, its parent is ended, or the user is suspended or deleted, it is refused within 5 seconds. Groups and attributes come from the record of the user, so they are those of now.
- A service that has an older version of this package refuses the credential of a run: it has no session.
- A request without `Authorization` is anonymous. A wrong credential is refused at once.
- A signing key signs a request and is never sent. A bearer value in the form of its public id or its secret is refused with `401 wrong_kind_of_key` and is not looked up. [`pkg/signing`](../signing/README.md) is for the service that checks the signature.
- A verifier takes tokens for one audience. Without `Config.Audience` that is `odin`, and a token may name others beside it. With another audience, the token names exactly that one. None can be made that takes any audience.
- A verifier with another audience takes only a token of a person in one of the platform's own applications (`first_party: true`). It answers a call without a credential with `401 missing_credentials`. A key, any request with the header `odin-user`, a token of a service and one of another application are `401 invalid_token`. `Caller.Audience` then names the audience. It is empty for the ordinary verifier.
- A token is ES256, with Heimdall's signing keys from `<base>/heimdall/.well-known/jwks.json`. The keys are read again hourly and are used for up to a day while Heimdall does not answer.
- A key begins with `odk_`. Only its SHA-256 hash is looked up.
- Only a token with `first_party: true` acts as the user. Any other is another application's: `Caller.App`, no `Role`, and `Scopes` from the claim `scope` (at most 20, each 1 to 64 of `a-z0-9._`, or the token is refused).
- `Caller.Rights` is there only in a token with a role, of one of the platform's own applications. Package `authz` says which of them count: the lists of a manager, and for another role the grants that a product registered. A claim `rights` of another form, or with more than 20 entries, is no right.
- `Caller.Recent` tells whether `SignedInAt` is less than 10 minutes ago, and not known never is. A service that refuses for it answers `forbidden` with the reason `sign_in_again`. `Caller.SaysSignedInAt` is false when the token does not name the time at all, as one of an older Heimdall; a newer one writes `null` when it does not know.
- `Caller.OwnApp` is true only with `App`, and only when the claim `own_app` is exactly `true` and the token names a client. A service's token with the claim is refused. A token that has both `first_party` and `own_app`, with whatever values, is refused.
- Three fields say how sure the person behind a token is. Only a token of one of the platform's own applications has them, never a key, and none gives a permission. A claim that is missing or has another form is "not known", and a service that decides by the field refuses then.

  | Field | Claim | What it says | Not known |
  |---|---|---|---|
  | `IdentitiesChangedAt` | `identities_changed_at`, milliseconds | Since when somebody else may be able to sign in to the account. 1970 is never | `nil`, also while Heimdall's database has no leader |
  | `SignedInAt` | `auth_time`, seconds | When the person signed in. A renewal does not move it. The time of the token (`iat`) is no substitute: that is the last renewal | the zero time, which is not the same as long ago |
  | `AMR` | `amr` | How the person signed in: `pwd`, `otp` for a mailed code, `passkey`, `sso` for a provider, and `mfa` beside it when a time-based code followed | empty |

- An `auth_time` that is there and cannot be read, such as one in milliseconds, writes the log line `token.auth_time_not_read` once for each start.
- For an act that needs a second person, refuse `otp` without `mfa`, **and** a confirmation that is older than `IdentitiesChangedAt`. One without the other is not enough, and the two are enough only with a Heimdall that has [heimdall 24](https://github.com/iRavenIO/heimdall/issues/24).
- `IdentitiesChangedAt` does not rise when an administrator changes, switches or deletes a sign-in provider. The event `odin.heimdall.config.changed` with `kind` `provider` tells of it, with the provider's `id` and `by`. A service that shows confirmations follows it.
- A revocation takes effect within 5 seconds.
- `Caller.Client` of a key is the key client that Heimdall published with it, `kcl_` and a ULID. It stays the same when the key is replaced. A key without one, or with a value of another form, has an empty `Client`. It decides nothing: permissions, rate limits and kept answers go by the key.
- A key names a user with the header `odin-user` only with the scope `act_for_user`, unless it is that user's own key.
- Such a user must have the published record `heimdall:user:<id>`, or the call is `403 forbidden`. The caller then has the user's `Groups` and `Attrs`, and the role in `ActingRole`, which gives no permission. The record is remembered for 4 seconds.
- `Verifier.Published(ctx, user)` reads that record for a service whose rules read the role and the attributes of the owner of a user's own key. A record that is missing or of another form is "not found"; only a cache that does not answer is an error. It gives no permission.
- A revocation entry that cannot be read refuses. A wrong entry never admits.

## Test

```sh
go test ./pkg/credential
```

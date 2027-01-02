# internal/mail

The service `mail`. It takes the command `odin.cmd.mail.send` from the stream `MAIL`, renders the mail's template and sends it over SMTP.

## Files

- `consume.go`: the `Service`, the reading of a request, the repeats, the limit, the retries and the events.
- `template.go`: asking a front end for a template, keeping it by its `ETag`, and placing the values.
- `builtin.go`: per mail the required variables and the built-in text in `en`, `nl`, `de` and `fr`; the rules of the mails that have some; the sentences for the codes of Dagr's mails.
- `smtp.go`: `Config`, `Deliver`, `Send` and the errors. `internal/resources` uses `Send` to test the settings.
- `*_test.go`: the tests.

Every template also gets `brand_name`, `brand_logo_url`, `brand_logo_dark_url`, `brand_color` and `base_url`; a request cannot set them. `brand_logo_dark_url` is shown on dark grounds; without that setting it holds the first logo.

A template may give `words`, sentences for values (`template.go`). `words` of a wrong form are ignored whole. The built-in alert is in English, with its own words (`builtin.go`).

Dagr's mails have no template of a front end: the built-in text is the mail. `dagr/run_ended`, `dagr/not_started` and `dagr/schedule_held` each take a code, `outcome` or `reason`, from a closed list of `pkg/mailcode` and says it in words in the mail's language. A request with a code that is not in the list is dropped as `invalid`. `name` is one line of at most 120 characters and may be empty; such a request is dropped when it has a line break. `dagr/confirm_due` asks a keeper to confirm a schedule and takes `name`, `date` (a day such as `2027-02-01`) and `link`. `dagr/several` stands for many mails and takes `count` (a whole number from 2) and `link`. A value with another form is dropped as `invalid`. These mails never hold what an agent was asked or what it answered.

Odin adds to every mail `brand_accent` and `brand_on_accent`, the ground of the button and the word on it, made readable as the pages do it (`brand.go`); without a brand colour of its own they are left out. It writes `started_at` in words, in the language of the mail (en, nl, de; English else).

## Use

```sh
odin mail
```

```go
c := mail.Config{Host: "mail.example.com", Port: 587, Encryption: mail.StartTLS, FromAddress: "odin@example.com"}
err := mail.Send(ctx, (&net.Dialer{}).DialContext, c, "ann@example.com", "Hello", "The text.")
```

## Depends on

`pkg/queue`, `pkg/cache`, `pkg/clock`, `pkg/ids`, `pkg/logx`, `pkg/netguard`, `pkg/settings`, and Heimdall's published record `heimdall:mail:<user>`. `internal/app`, `internal/resources` and `internal/config` import it.

## Rules

- No address, code, link or name goes into a log, a metric, an event, an alert or a cache key. An error holds no address and none of the mail server's words.
- A value with a line break cannot add a header. A value in HTML is escaped.
- With `starttls`, a server that does not offer it gets nothing. A password is never sent without TLS.
- A request is claimed for one minute before the work. It is marked for good just before the server is told that the message ends. From then on it is not sent again, unless the server says that it did not take it or the line breaks while it answers.
- A temporary failure is tried again after 1, 5 and 15 minutes while the request has not expired. An answer of class 5 is final.
- Every address a connection is made to passes `pkg/netguard`. Templates come from inside the installation, so private addresses are allowed for them.

## Test

```sh
go test ./internal/mail
go test -tags=integration ./internal/mail
```

The second needs the development stack. Each test uses a stream, a consumer and addresses of its own, and removes what it made.

## Not finished

- The front ends that serve templates are not built.
- The alert `odin.mail.template_broken` is raised and never cleared.

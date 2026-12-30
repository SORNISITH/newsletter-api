# newsletter-api: Newsletter with confirmed emails

**[Example](https://sornisith.github.io/example/newsletter-api)**

Visitors leave their email and confirm it with a link, then your posts reach them. Every email has a link to stop. Works with SQLite, PostgreSQL and MySQL.

## Configuration

```go
news := newsletterapi.New(newsletterapi.Config{
	Router: r, DB: db.DB, Dialect: string(db.Dialect), URL: "https://example.com", Brand: "My shop",
	Send: func(ctx context.Context, to, subject, text string) error {
		return mail.Send(ctx, mailapi.Message{To: to, Subject: subject, Text: text})
	},
})
err := news.Init()
sent, err := news.Post(ctx, "2026-12", "New in December", "Hello ...")
```

### Config

| Field | Type | Default |
| --- | --- | --- |
| `DB` | `*sql.DB` | required |
| `Send` | `func(ctx, to, subject, text string) error` | required |
| `URL` | `string` | required, for the links in emails |
| `Router` | `gin.IRouter` | none = no routes |
| `Dialect` | `string` | `"sqlite"`, `"postgres"`, `"mysql"` |
| `Table` | `string` | `"nz_newsletter"` |
| `Prefix` | `string` | `"/api/newsletter"` |
| `Brand` | `string` | `"Newsletter"` |
| `ConfirmText` | `string` | `"Yes, send me news"` |
| `Limit` | `gin.HandlerFunc` | `guardapi.Limit(1, 5)` |
| `Admin` | `gin.HandlerFunc` | none = no admin route |
| `Logger` | `*slog.Logger` | `slog.Default()` |

## Custom

```go
jobs.Handle("news", func(ctx context.Context, data []byte) error { // again after an error: only the readers who did not get it
	_, err := news.Post(ctx, "2026-12", "New in December", string(data))
	return err
})
jobs.Every("clean newsletter", 24*time.Hour, func(ctx context.Context) error { _, err := news.Clean(ctx); return err })
```

## API

- `newsletterapi.New(config Config) *Module`, `(m *Module) Init() error`
- `Join(ctx, email) error`, `Confirm(ctx, token) error`, `Leave(ctx, token) error`
- `Post(ctx, id, subject, text) (sent int, err error)`: the same `id` sends only to readers who did not get it; one wrong address does not stop the others, 5 errors in a row do
- `Count(ctx) (int64, error)`, `Clean(ctx) (int64, error)`: deletes addresses without an answer for 7 days

## Endpoints

| Method | Path | Returns |
| --- | --- | --- |
| `POST` | `/api/newsletter` `{"email": ""}` | `{"message": ""}`, the same for every address |
| `GET` `POST` | `/api/newsletter/confirm?token=` | page with a button / confirmed |
| `GET` `POST` | `/api/newsletter/leave?token=` | page with a button / deleted |
| `GET` | `/api/newsletter` | `{"confirmed": 12}`, admin |

## Limits

- Emails go out one after another: for thousands of readers use an email service in `Send`.
- When the server stops in the middle of one email, this one reader misses the post.
- Tables: `nz_newsletter`, `nz_newsletter_sent`.
- Plain text only.

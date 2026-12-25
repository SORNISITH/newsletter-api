// Package newsletterapi:
//
//	news := newsletterapi.New(newsletterapi.Config{Router: r, DB: db.DB, Dialect: string(db.Dialect), URL: "https://example.com", Send: sendMail})
//	err := news.Init()
//	sent, err := news.Post(ctx, "2026-12", "New in December", "Hello ...")
//
// Routes: POST /api/newsletter  GET POST /api/newsletter/confirm  GET POST /api/newsletter/leave
// Custom: Config{Brand: "My shop", ConfirmText: "Yes, send me news"}
package newsletterapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	dbtable "github.com/SORNISITH/db-table"
	guardapi "github.com/SORNISITH/guard-api"
	"github.com/gin-gonic/gin"
)

//go:embed page.html
var pageHTML string

var page = template.Must(template.New("").Parse(pageHTML))

// Subscriber [Public]: a person who wants the emails.
type Subscriber struct {
	Email     string `json:"email" db:"email,key,size=254"`
	Token     string `json:"-" db:"token,size=40,unique"`
	Confirmed bool   `json:"confirmed" db:"confirmed"`
	AskedAt   int64  `json:"asked_at" db:"asked_at,index"`
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
}

// sent [Private]: one post for one person, so nobody gets a post twice.
type sent struct {
	ID    string `db:"id,key,size=64"` // hash of post and token
	Post  string `db:"post,size=100,index"`
	Token string `db:"token,size=40,index"`
}

// Config [Public]: settings and dependencies.
type Config struct {
	Router      gin.IRouter                                               // r, or nil -> no routes
	DB          *sql.DB                                                   // required
	Dialect     string                                                    // "sqlite" (default) | "postgres" | "mysql"
	Table       string                                                    // "nz_newsletter" (default)
	Prefix      string                                                    // "/api/newsletter" (default)
	URL         string                                                    // required, "https://example.com", for the links in emails
	Send        func(ctx context.Context, to, subject, text string) error // required, func(...) error { return mail.Send(ctx, mailapi.Message{To: to, Subject: subject, Text: text}) }
	Brand       string                                                    // "Newsletter" (default)
	ConfirmText string                                                    // "Yes, send me news" (default), text of the button
	Limit       gin.HandlerFunc                                           // guardapi.Limit(1, 5) (default), for each visitor
	Admin       gin.HandlerFunc                                           // perms.Require("newsletter", "manage"); nil -> no admin route
	Logger      *slog.Logger                                              // slog.Default() (default)
}

// Module [Public]: collects confirmed email addresses and sends posts.
type Module struct {
	config Config
	table  dbtable.Table[Subscriber]
	sent   dbtable.Table[sent]
}

// Error [Public]: a message for the user with its HTTP status.
type Error struct {
	Status  int
	Message string
}

// Error [Public]: returns the message.
func (e *Error) Error() string { return e.Message }

// ErrLink [Public]: the link is old or wrong.
var ErrLink error = &Error{http.StatusNotFound, "this link does not work any more"}

// New [Public]: creates the module.
func New(config Config) *Module {
	or := func(value *string, fallback string) {
		if *value == "" {
			*value = fallback
		}
	}
	or(&config.Dialect, "sqlite")
	or(&config.Table, "nz_newsletter")
	or(&config.Prefix, "/api/newsletter")
	or(&config.Brand, "Newsletter")
	or(&config.ConfirmText, "Yes, send me news")
	if config.Limit == nil {
		config.Limit = guardapi.Limit(1, 5)
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	config.URL = strings.TrimRight(config.URL, "/")
	return &Module{config, dbtable.Table[Subscriber]{DB: config.DB, Dialect: config.Dialect, Name: config.Table}, dbtable.Table[sent]{DB: config.DB, Dialect: config.Dialect, Name: config.Table + "_sent"}}
}

// Init [Public]: creates the table and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if address, err := url.Parse(c.URL); c.DB == nil || c.Send == nil || err != nil || address.Host == "" {
		return errors.New("newsletter-api: DB, Send and URL are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := errors.Join(m.table.Sync(ctx), m.sent.Sync(ctx)); err != nil {
		return fmt.Errorf("newsletter-api: %w", err)
	}
	if c.Router == nil {
		return nil
	}
	c.Router.POST(c.Prefix, c.Limit, m.handleJoin)
	// Mail programs open links by themselves, so only the button (POST) changes something.
	for _, step := range []string{"confirm", "leave"} {
		c.Router.GET(c.Prefix+"/"+step, m.handleAsk(step))
		c.Router.POST(c.Prefix+"/"+step, m.handleStep(step))
	}
	if c.Admin != nil {
		c.Router.GET(c.Prefix, c.Admin, m.handleCount)
	}
	return nil
}

// link [Private]: returns the address of a page in an email.
func (m *Module) link(step, token string) string {
	return m.config.URL + m.config.Prefix + "/" + step + "?token=" + token
}

// Join [Public]: sends the confirm email, at most one in 10 minutes to an address; a confirmed address gets nothing.
func (m *Module) Join(ctx context.Context, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if address, err := mail.ParseAddress(email); err != nil || address.Address != email || len(email) > 254 {
		return &Error{http.StatusBadRequest, "wrong email"}
	}
	at := time.Now().UnixMilli()
	found, err := m.table.Find(ctx, "WHERE email = ?", email)
	if err != nil {
		return err
	}
	s := Subscriber{Email: email, Token: strings.ToLower(rand.Text()), AskedAt: at, CreatedAt: at}
	if len(found) == 0 {
		if err := m.table.Insert(ctx, s); err != nil {
			// The same address at the same moment: the other request sends the email.
			if again, findErr := m.table.Find(ctx, "WHERE email = ?", email); findErr == nil && len(again) == 1 {
				return nil
			}
			return err
		}
	} else {
		s = found[0]
		n, err := m.table.Exec(ctx, "UPDATE {t} SET asked_at = ? WHERE email = ? AND confirmed = ? AND asked_at < ?", at, email, false, at-(10*time.Minute).Milliseconds())
		if err != nil || n == 0 {
			return err
		}
	}
	text := "Please confirm that you want emails from " + m.config.Brand + ":\n\n" + m.link("confirm", s.Token) + "\n\nYou did not ask for this? Then ignore this email."
	if err := m.config.Send(ctx, email, "Confirm your email", text); err != nil {
		// Let the person try again at once.
		_, undo := m.table.Exec(context.WithoutCancel(ctx), "UPDATE {t} SET asked_at = 0 WHERE email = ? AND confirmed = ?", email, false)
		return errors.Join(err, undo)
	}
	return nil
}

// Confirm [Public]: starts the emails for the address of the token.
func (m *Module) Confirm(ctx context.Context, token string) error {
	if _, err := m.table.Exec(ctx, "UPDATE {t} SET confirmed = ? WHERE token = ?", true, token); err != nil {
		return err
	}
	found, err := m.table.Find(ctx, "WHERE token = ?", token)
	if err == nil && len(found) == 0 {
		err = ErrLink
	}
	return err
}

// Leave [Public]: deletes the address of the token.
func (m *Module) Leave(ctx context.Context, token string) error {
	_, err := m.table.Exec(ctx, "DELETE FROM {t} WHERE token = ?", token)
	if err == nil {
		_, err = m.sent.Exec(ctx, "DELETE FROM {t} WHERE token = ?", token)
	}
	return err
}

// Post [Public]: sends a text to every confirmed address; call it again with the same ID for the addresses with an error.
func (m *Module) Post(ctx context.Context, id, subject, text string) (count int, err error) {
	if id == "" || len(id) > 100 || strings.TrimSpace(subject) == "" || strings.TrimSpace(text) == "" {
		return 0, errors.New("newsletter-api: ID (100 letters), subject and text are required")
	}
	last, failed, row := "", 0, 0
	var problem error
	for {
		people, err := m.table.Find(ctx, "WHERE confirmed = ? AND email > ? AND token NOT IN (SELECT token FROM "+m.config.Table+"_sent WHERE post = ?) ORDER BY email LIMIT 100", true, last, id)
		if err != nil {
			return count, err
		}
		if len(people) == 0 {
			if failed > 0 {
				err = fmt.Errorf("newsletter-api: %d emails not sent, the last error: %w", failed, problem)
			}
			return count, err
		}
		for _, s := range people {
			last = s.Email
			hash := sha256.Sum256([]byte(id + "\x00" + s.Token))
			mark := sent{hex.EncodeToString(hash[:]), id, s.Token}
			// Marked first: a stop here loses one email, it never sends two.
			if err := m.sent.Insert(ctx, mark); err != nil {
				if done, findErr := m.sent.Find(ctx, "WHERE id = ?", mark.ID); findErr == nil && len(done) > 0 {
					continue // another server sends it
				}
				return count, err
			}
			err := m.config.Send(ctx, s.Email, subject, text+"\n\n--\nNo more emails: "+m.link("leave", s.Token))
			if err == nil {
				count, row = count+1, 0
				continue
			}
			if _, undo := m.sent.Exec(context.WithoutCancel(ctx), "DELETE FROM {t} WHERE id = ?", mark.ID); undo != nil {
				return count, errors.Join(err, undo)
			}
			// One wrong address does not stop the others, a broken mail server does.
			if failed, row, problem = failed+1, row+1, err; row == 5 || ctx.Err() != nil {
				return count, fmt.Errorf("newsletter-api: stopped after %d emails: %w", count, err)
			}
		}
	}
}

// Count [Public]: returns the number of confirmed addresses.
func (m *Module) Count(ctx context.Context) (n int64, err error) {
	is := "?"
	if m.config.Dialect == "postgres" {
		is = "$1"
	}
	err = m.config.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+m.config.Table+" WHERE confirmed = "+is, true).Scan(&n)
	return n, err
}

// Clean [Public]: deletes addresses that were not confirmed for 7 days, call it every day.
func (m *Module) Clean(ctx context.Context) (int64, error) {
	return m.table.Exec(ctx, "DELETE FROM {t} WHERE confirmed = ? AND created_at < ? AND asked_at < ?", false, time.Now().AddDate(0, 0, -7).UnixMilli(), time.Now().AddDate(0, 0, -7).UnixMilli())
}

// answer [Private]: writes the value, or the error.
func (m *Module) answer(c *gin.Context, value any, err error) {
	c.Header("Cache-Control", "no-store")
	var refused *Error
	switch {
	case errors.As(err, &refused):
		c.JSON(refused.Status, gin.H{"error": refused.Message})
	case err != nil:
		m.config.Logger.Error("newsletter-api: "+c.Request.Method+" "+c.FullPath(), "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "something went wrong, try again"})
	case value == nil:
		c.Status(http.StatusNoContent)
	default:
		c.JSON(http.StatusOK, value)
	}
}

// body [Private]: reads the JSON body, or answers 400.
func body(c *gin.Context, into any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(into); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
		return false
	}
	return true
}

// handleJoin [Route]: POST /api/newsletter
func (m *Module) handleJoin(c *gin.Context) {
	var in struct{ Email, Website string }
	if !body(c, &in) {
		return
	}
	var err error
	if in.Website == "" { // hidden field: only robots fill it in
		err = m.Join(c.Request.Context(), in.Email)
	}
	// The same answer for every address, so nobody learns who is on the list.
	m.answer(c, gin.H{"message": "Look in your inbox and confirm your email."}, err)
}

// show [Private]: writes a small page.
func (m *Module) show(c *gin.Context, status int, title, button string) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer") // the address holds the token
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(status)
	if err := page.Execute(c.Writer, gin.H{"Brand": m.config.Brand, "Title": title, "Button": button, "Token": c.Query("token")}); err != nil {
		m.config.Logger.Error("newsletter-api: page", "error", err)
	}
}

// handleAsk [Route]: GET /api/newsletter/confirm?token=  GET /api/newsletter/leave?token=
func (m *Module) handleAsk(step string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if step == "confirm" {
			m.show(c, http.StatusOK, "Do you want our emails?", m.config.ConfirmText)
			return
		}
		m.show(c, http.StatusOK, "Stop our emails?", "Stop the emails")
	}
}

// handleStep [Route]: POST /api/newsletter/confirm?token=  POST /api/newsletter/leave?token=
func (m *Module) handleStep(step string) gin.HandlerFunc {
	return func(c *gin.Context) {
		do, done := m.Confirm, "Thank you, you are on the list."
		if step == "leave" {
			do, done = m.Leave, "Done. You get no more emails."
		}
		switch err := do(c.Request.Context(), c.Query("token")); {
		case errors.Is(err, ErrLink):
			m.show(c, http.StatusNotFound, "This link does not work any more.", "")
		case err != nil:
			m.config.Logger.Error("newsletter-api: "+step, "error", err)
			m.show(c, http.StatusInternalServerError, "Something went wrong, try again.", "Try again")
		default:
			m.show(c, http.StatusOK, done, "")
		}
	}
}

// handleCount [Route]: GET /api/newsletter
func (m *Module) handleCount(c *gin.Context) {
	n, err := m.Count(c.Request.Context())
	m.answer(c, gin.H{"confirmed": n}, err)
}

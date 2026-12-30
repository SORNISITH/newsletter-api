// Demo of newsletter-api: go run ./example, then open http://127.0.0.1:8103
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"

	newsletterapi "github.com/SORNISITH/newsletter-api"
	themeui "github.com/SORNISITH/theme-ui"
	"github.com/gin-gonic/gin"
	_ "modernc.org/sqlite"
)

//go:embed index.html
var pageText string

var page = template.Must(template.New("page").Parse(pageText))

// email [Private]: one message kept by the fake mail sender.
type email struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

// check [Private]: stops the demo on a setup error.
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

// tokenFrom [Private]: finds the confirm or leave token in an email text.
func tokenFrom(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, "token=") {
			continue
		}
		u, err := url.Parse(line)
		if err == nil {
			if token := u.Query().Get("token"); token != "" {
				return token
			}
		}
	}
	return ""
}

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	check(err)
	db.SetMaxOpenConns(1)
	var (
		mu     sync.Mutex
		outbox []email
	)
	send := func(_ context.Context, to, subject, text string) error {
		mu.Lock()
		outbox = append(outbox, email{To: to, Subject: subject, Text: text})
		mu.Unlock()
		return nil
	}
	r := gin.New()
	check(themeui.New(themeui.Config{Router: r, Pick: func(c *gin.Context) themeui.Theme {
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		return theme
	}}).Init())
	r.GET("/", func(c *gin.Context) {
		if name, set := c.GetQuery("theme"); set {
			if theme, ok := themeui.Find(name); ok {
				c.SetCookie("theme", theme.Name, 0, "/", "", false, true)
			} else {
				c.SetCookie("theme", "", -1, "/", "", false, true)
			}
			c.Redirect(http.StatusSeeOther, "/")
			return
		}
		name, _ := c.Cookie("theme")
		theme, _ := themeui.Find(name)
		c.Header("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(c.Writer, gin.H{"Themes": themeui.Themes, "Theme": theme}); err != nil {
			log.Print(err)
		}
	})
	news := newsletterapi.New(newsletterapi.Config{
		Router: r, DB: db, Dialect: "sqlite", URL: "http://127.0.0.1:8103", Brand: "Demo News",
		Limit: func(*gin.Context) {}, Admin: func(*gin.Context) {}, Send: send,
	})
	check(news.Init())
	// Seed one confirmed reader using the confirmation link from the fake email.
	ctx := context.Background()
	check(news.Join(ctx, "ann@example.com"))
	mu.Lock()
	token := tokenFrom(outbox[len(outbox)-1].Text)
	mu.Unlock()
	check(news.Confirm(ctx, token))
	r.GET("/demo/outbox", func(c *gin.Context) {
		mu.Lock()
		items := append([]email{}, outbox...)
		mu.Unlock()
		c.JSON(http.StatusOK, items)
	})
	r.POST("/demo/post", func(c *gin.Context) {
		var in struct {
			ID, Subject, Text string
		}
		if err := c.ShouldBindJSON(&in); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
			return
		}
		sent, err := news.Post(c.Request.Context(), in.ID, in.Subject, in.Text)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"sent": sent})
	})
	check(r.Run("127.0.0.1:8103"))
}

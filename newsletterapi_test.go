package newsletterapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	dbconnector "github.com/SORNISITH/db-connector"
	"github.com/gin-gonic/gin"
)

func call(t *testing.T, r http.Handler, user, method, path, body string, status int, into any) string {
	t.Helper()
	q := httptest.NewRequest(method, path, strings.NewReader(body))
	q.Header.Set("X-User", user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, q)
	if w.Code != status {
		t.Fatalf("%s %s %s: %d, want %d: %s", user, method, path, w.Code, status, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err, w.Body)
		}
	}
	return w.Body.String()
}

func onlyBoss(c *gin.Context) {
	if c.GetHeader("X-User") != "boss" {
		c.AbortWithStatus(http.StatusForbidden)
	}
}

func TestNewsletter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	eachDatabase(t, func(t *testing.T, db *sql.DB, dialect, table string) {
		r, ctx := gin.New(), t.Context()
		var mu sync.Mutex
		mails, broken := map[string][]string{}, ""
		m := New(Config{Router: r, DB: db, Dialect: dialect, Table: table, URL: "https://example.com/", Brand: "<Shop>", Admin: onlyBoss, Limit: func(*gin.Context) {},
			Send: func(_ context.Context, to, subject, text string) error {
				mu.Lock()
				defer mu.Unlock()
				if to == broken || broken == "all" {
					return errors.New("mail server down")
				}
				mails[to] = append(mails[to], text)
				return nil
			}})
		if New(Config{DB: db, Send: m.config.Send}).Init() == nil {
			t.Error("starts without URL")
		}
		if err := m.Init(); err != nil {
			t.Fatal(err)
		}
		const path = "/api/newsletter"
		call(t, r, "", "POST", path, `{"email":"wrong"}`, 400, nil)
		call(t, r, "", "POST", path, `{"email":"bot@example.com","website":"x"}`, 200, nil)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if err := m.Join(ctx, " Ann@Example.com "); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		same := call(t, r, "", "POST", path, `{"email":"ann@example.com"}`, 200, nil)
		if len(mails["ann@example.com"]) != 1 || len(mails) != 1 {
			t.Fatal(mails)
		}
		link := func(email, step string) string {
			t.Helper()
			all := mails[email]
			_, after, found := strings.Cut(all[len(all)-1], "https://example.com/api/newsletter/"+step)
			if !found {
				t.Fatal("no link in ", all)
			}
			return path + "/" + step + strings.Fields(after)[0]
		}
		confirm := link("ann@example.com", "confirm")
		if text := call(t, r, "", "GET", confirm, "", 200, nil); !strings.Contains(text, "<form") || strings.Contains(text, "<Shop>") {
			t.Error(text)
		}
		if n, err := m.Count(ctx); n != 0 || err != nil {
			t.Fatal("opening the link is enough", n, err)
		}
		if sent, err := m.Post(ctx, "1", "News", "Hello"); sent != 0 || err != nil {
			t.Fatal("sent without confirmation", err)
		}
		call(t, r, "", "POST", path+"/confirm?token=wrong", "", 404, nil)
		call(t, r, "", "POST", confirm, "", 200, nil)
		call(t, r, "", "POST", confirm, "", 200, nil)
		if again := call(t, r, "", "POST", path, `{"email":"ann@example.com"}`, 200, nil); again != same || len(mails["ann@example.com"]) != 1 {
			t.Error("the answer shows who is on the list")
		}
		for _, email := range []string{"bob@example.com", "cat@example.com"} {
			call(t, r, "", "POST", path, `{"email":"`+email+`"}`, 200, nil)
			call(t, r, "", "POST", link(email, "confirm"), "", 200, nil)
		}
		broken = "bob@example.com"
		if sent, err := m.Post(ctx, "1", "News", "Hello"); sent != 2 || err == nil {
			t.Fatal(sent, err)
		}
		broken = ""
		if sent, err := m.Post(ctx, "1", "News", "Hello"); sent != 1 || err != nil {
			t.Fatal(sent, err)
		}
		all := broken
		broken = "all"
		if sent, err := m.Post(ctx, "2", "News", "Hello"); sent != 0 || err == nil {
			t.Fatal(sent, err)
		}
		broken = all
		if sent, err := m.Post(ctx, "2", "News", "Hello"); sent != 3 || err != nil {
			t.Fatal(sent, err)
		}
		if sent, _ := m.Post(ctx, "1", "News", "Hello"); sent != 0 {
			t.Fatal("sent two times")
		}
		for email, all := range mails {
			if len(all) != 3 {
				t.Error(email, all)
			}
		}
		call(t, r, "", "GET", link("ann@example.com", "leave"), "", 200, nil)
		if n, _ := m.Count(ctx); n != 3 {
			t.Error("opening the link removes the address")
		}
		call(t, r, "", "POST", link("ann@example.com", "leave"), "", 200, nil)
		call(t, r, "", "GET", path, "", 403, nil)
		if text := call(t, r, "boss", "GET", path, "", 200, nil); !strings.Contains(text, `"confirmed":2`) {
			t.Error(text)
		}
		if n, err := m.Clean(ctx); n != 0 || err != nil {
			t.Error(n, err)
		}
	})
}

func eachDatabase(t *testing.T, test func(t *testing.T, db *sql.DB, dialect, table string)) {
	for name, dsn := range map[string]string{
		"sqlite":   filepath.Join(t.TempDir(), "test.db"),
		"postgres": env("DB_TEST_POSTGRES_DSN", "postgres://nzshare:nzshare@127.0.0.1:5432/nzshare?sslmode=disable"),
		"mysql":    env("DB_TEST_MYSQL_DSN", "nzshare:nzshare@tcp(127.0.0.1:3306)/nzshare?parseTime=true"),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			db, err := dbconnector.Open(ctx, dbconnector.Config{Dialect: dbconnector.Dialect(name), DSN: dsn})
			if err != nil {
				if name == "sqlite" {
					t.Fatal(err)
				}
				t.Skip("no server: ", err)
			}
			table := fmt.Sprintf("nz_test_%d", time.Now().UnixNano()%1e10)
			t.Cleanup(func() {
				if _, err := db.DB.Exec("DROP TABLE IF EXISTS " + table + ", " + table + "_sent"); err != nil && name != "sqlite" {
					t.Error(err)
				}
				db.Close()
			})
			test(t, db.DB, name, table)
		})
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

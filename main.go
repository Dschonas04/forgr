// Forgr: eigenes Git-Hosting. Repositories über HTTPS (Smart HTTP mit
// Zugriffstoken), Weboberfläche mit Dateien, Zweigen, Commits und Diffs,
// README-Anzeige, Issues, Mitglieder mit Rechten, Import von anderen Servern.
package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/Dschonas04/baukasten/sso"
	"github.com/Dschonas04/baukasten/web"
	"github.com/jackc/pgx/v5/pgxpool"
)

type App struct {
	// verwaltung: Änderungen an Konten, Rollen und Anmeldung laufen nacheinander.
	verwaltung sso.Sperre
	admins     []string // Vorgabe des Betreibers
	db         *pgxpool.Pool
	sso        *sso.SSO
	v          Vorlagen
	repos      string
	hooks      *Hooks
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := &App{
		db:    datenbank(ctx, web.Umgebung("FORGR_DB", "postgres://forgr:forgr@localhost:5432/forgr?sslmode=disable")),
		sso:   sso.NeuesSSO("Forgr", web.Umgebung("FORGR_SSO_DATEI", "./einstellungen/sso.json"), "FORGR_SSO_AUS"),
		v:     ladeVorlagen(),
		repos: web.Umgebung("FORGR_REPOS", "./repos"),
	}
	a.admins = adminListe(web.Umgebung("FORGR_ADMIN", ""))
	a.sso.ErstesKonto = a.ersterAdmin
	a.sso.KontoWeg = a.adminEntziehen
	a.sso.Frei = []string{"/statisch/", "/healthz"}
	// git über HTTPS meldet sich mit Zugriffstoken an, nicht mit Sitzung.
	a.sso.Durchlass = func(r *http.Request) bool { return gitPfad.MatchString(r.URL.Path) }
	if err := os.MkdirAll(a.repos, 0o750); err != nil {
		log.Fatalf("Repos: %v", err)
	}

	a.hooks = neueHooks(web.Umgebung("FORGR_WEBHOOK_ZIELE", ""), web.Umgebung("FORGR_WEBHOOK_GEHEIMNIS", ""))
	go a.spiegelLauf(ctx, spiegelListe(web.Umgebung("FORGR_SPIEGEL", "")),
		web.Umgebung("FORGR_SPIEGEL_HOST", "github.com"), web.Umgebung("FORGR_SPIEGEL_TOKEN", ""))

	adresse := ":" + web.Umgebung("FORGR_PORT", "8380")
	srv := &http.Server{Addr: adresse, Handler: a.wege(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("Forgr %s lauscht auf %s", version, adresse)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	<-ctx.Done()
	ende, abbruch := context.WithTimeout(context.Background(), 10*time.Second)
	defer abbruch()
	srv.Shutdown(ende)
}

// gitPfad: /<besitzer>/<repo>.git/...
var gitPfad = regexp.MustCompile(`^/([a-z0-9][a-z0-9._-]*)/([A-Za-z0-9][A-Za-z0-9._-]*)\.git(/.*)?$`)

func (a *App) wege() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", web.Gesund)
	m.HandleFunc("GET /favicon.svg", web.Logo(webDateien))
	m.HandleFunc("GET /favicon.ico", web.Logo(webDateien))
	m.Handle("GET /statisch/", web.Statisch(webDateien))
	a.sso.Wege(m, a.angemeldet)

	m.HandleFunc("GET /{$}", a.start)
	m.HandleFunc("GET /neu", a.neuFormular)
	m.HandleFunc("POST /neu", a.neuAnlegen)
	m.HandleFunc("GET /gruppen", a.gruppenSeite)
	m.HandleFunc("POST /gruppen", a.gruppeAendern)
	m.HandleFunc("GET /tokens", a.tokens)
	m.HandleFunc("POST /tokens", a.tokenAnlegen)
	m.HandleFunc("POST /tokens/{id}/loeschen", a.tokenLoeschen)

	// Repository-Seiten in einem eigenen Router: /{b}/{r} würde sonst mit
	// /statisch/ und /sso/ kollidieren.
	rm := http.NewServeMux()
	rm.HandleFunc("GET /{b}/{r}", a.repoStart)
	rm.HandleFunc("GET /{b}/{r}/baum/{rest...}", a.baum)
	rm.HandleFunc("GET /{b}/{r}/datei/{rest...}", a.datei)
	rm.HandleFunc("GET /{b}/{r}/roh/{rest...}", a.roh)
	rm.HandleFunc("GET /{b}/{r}/commits/{rest...}", a.commits)
	rm.HandleFunc("GET /{b}/{r}/commit/{sha}", a.commit)
	rm.HandleFunc("GET /{b}/{r}/einstellungen", a.einstellungen)
	rm.HandleFunc("POST /{b}/{r}/einstellungen", a.einstellungenSpeichern)
	rm.HandleFunc("POST /{b}/{r}/mitglied", a.mitgliedSetzen)
	rm.HandleFunc("POST /{b}/{r}/team", a.teamRecht)
	rm.HandleFunc("POST /{b}/{r}/webhook", a.webhookAendern)
	rm.HandleFunc("POST /{b}/{r}/loeschen", a.repoLoeschen)
	rm.HandleFunc("GET /{b}/{r}/issues", a.issues)
	rm.HandleFunc("POST /{b}/{r}/issues/{n}/einordnen", a.issueEinordnen)
	rm.HandleFunc("GET /{b}/{r}/blame/{rest...}", a.blameSeite)
	rm.HandleFunc("GET /{b}/{r}/releases", a.releases)
	rm.HandleFunc("POST /{b}/{r}/releases", a.releaseSpeichern)
	rm.HandleFunc("GET /{b}/{r}/archiv/{tag...}", a.archiv)
	rm.HandleFunc("GET /{b}/{r}/mr", a.mrListe)
	rm.HandleFunc("POST /{b}/{r}/mr", a.mrAnlegen)
	rm.HandleFunc("GET /{b}/{r}/mr/{n}", a.mrZeigen)
	rm.HandleFunc("POST /{b}/{r}/mr/{n}", a.mrBeitrag)
	rm.HandleFunc("POST /{b}/{r}/mr/{n}/zusammen", a.mrZusammenfuehren)
	rm.HandleFunc("POST /{b}/{r}/issues", a.issueAnlegen)
	rm.HandleFunc("GET /{b}/{r}/issues/{n}", a.issue)
	rm.HandleFunc("POST /{b}/{r}/issues/{n}", a.issueKommentar)

	m.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		erstes := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)[0]
		switch erstes {
		case "statisch", "sso", "api", "neu", "tokens", "gruppen", "healthz":
			http.NotFound(w, r)
			return
		}
		rm.ServeHTTP(w, r)
	}))
	app := web.NurAngemeldet(a.sso, m)
	return web.Sicherheitskopf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := gitPfad.FindStringSubmatch(r.URL.Path); t != nil {
			a.git(w, r, t[1], t[2], t[3])
			return
		}
		if t := statusPfad.FindStringSubmatch(r.URL.Path); t != nil {
			a.statusMelden(w, r, t[1], t[2], t[3])
			return
		}
		app.ServeHTTP(w, r)
	}))
}

func (a *App) angemeldet(h http.HandlerFunc) http.HandlerFunc {
	// Anmeldung und Konten verwalten nur Admins; vor der Einrichtung, wer den
	// Code aus dem Log hat.
	darf := func(w http.ResponseWriter, r *http.Request) bool {
		if !a.sso.Geschuetzt() && a.sso.EinrichtungErlaubt(w, r) {
			return true
		}
		if _, ok := a.sso.Wer(r); !ok {
			http.Error(w, "Bitte anmelden", http.StatusUnauthorized)
			return false
		}
		if !a.istAdmin(r) {
			http.Error(w, "Nur für Admins", http.StatusForbidden)
			return false
		}
		return true
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !web.InhaltZuerst(w, r) {
			return
		}
		// Lesen und Testen ändern nichts und brauchen keine Sperre.
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.URL.Path == "/api/sso/testen" {
			if darf(w, r) {
				h(w, r)
			}
			return
		}
		// Der Anbieter wird vor der Sperre gefragt, und nur von Admins.
		if r.URL.Path == "/api/sso/einstellungen" {
			if !darf(w, r) {
				return
			}
			roh, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "Die Anfrage ist unvollständig", http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(roh))
			var ok bool
			if r, ok = a.sso.AusstellerVorab(w, r, roh); !ok {
				return
			}
		}
		// Erst sperren, dann prüfen: bis zum Speichern kann niemand die Rechte
		// entziehen, auf die sich die Prüfung stützt.
		a.verwaltung.FuehreAus(w, r, func(w http.ResponseWriter, r *http.Request) {
			if darf(w, r) {
				h(w, r)
			}
		})
	}
}

func (a *App) daten(r *http.Request, titel, nav string, d any) Daten {
	n, _ := a.sso.Wer(r)
	return Daten{App: "Forgr", Titel: titel, Nav: nav, Nutzer: n, Admin: a.istAdmin(r), D: d}
}

func basis(r *http.Request) string {
	schema := "http"
	if sso.Sicher(r) {
		schema = "https"
	}
	return schema + "://" + r.Host
}

var nameMuster = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func gueltigerName(n string) bool {
	return nameMuster.MatchString(n) && !strings.HasSuffix(n, ".git") && !strings.Contains(n, "..") &&
		n != "neu" && n != "tokens" && n != "statisch" && n != "sso" && n != "api" && n != "gruppen"
}

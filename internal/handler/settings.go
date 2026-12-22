package handler

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/barancezayirli/dsforms/internal/flash"
	"github.com/barancezayirli/dsforms/internal/urlsafe"
)

// SettingsStore is what the instance settings page needs from storage.
// Declared by this consumer; main.go pins *store.Store to it.
type SettingsStore interface {
	GetSetting(key string) (string, bool, error)
	SetSetting(key, value string) error
	DeleteSetting(key string) error
}

// SettingsEnv carries the environment defaults the DB can override. main.go
// fills it from config and CORS_ORIGIN at startup.
type SettingsEnv struct {
	CORSOrigins     string
	SMTPHost        string
	SMTPPort        int
	SMTPUser        string
	SMTPPass        string
	SMTPFrom        string
	SMTPTLSMode     string
	SMTPInsecureTLS bool
}

// SettingsHandler serves the instance-wide settings page.
type SettingsHandler struct {
	Base
	Store SettingsStore
	Env   SettingsEnv
}

type settingsData struct {
	PageData
	SettingsEnv
	Origins []string // effective CORS allowlist, one row per origin
	Error   string
}

// settingKeys lists every key the page owns. It is the one place that decides
// which POST fields are accepted.
var settingKeys = []string{
	"cors_origins", "smtp_host", "smtp_port", "smtp_user", "smtp_pass",
	"smtp_from", "smtp_tls", "smtp_insecure_tls",
}

// effective resolves one setting: a row that is present wins, including an
// empty value, so the UI can turn an ENV-supplied feature back off.
func (h *SettingsHandler) effective(key, fallback string) string {
	v, found, err := h.Store.GetSetting(key)
	if err != nil || !found {
		return fallback
	}
	return v
}

// SettingsPage renders the instance settings form.
func (h *SettingsHandler) SettingsPage(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, "")
}

func (h *SettingsHandler) render(w http.ResponseWriter, r *http.Request, msg string) {
	env := h.Env
	if env.SMTPTLSMode == "" {
		env.SMTPTLSMode = "auto"
	}
	cors := h.effective("cors_origins", env.CORSOrigins)
	origins := urlsafe.CORSOrigins(cors)
	env.CORSOrigins = strings.Join(origins, ",")
	env.SMTPHost = h.effective("smtp_host", env.SMTPHost)
	port := h.effective("smtp_port", strconv.Itoa(env.SMTPPort))
	if n, err := strconv.Atoi(port); err == nil {
		env.SMTPPort = n
	}
	env.SMTPUser = h.effective("smtp_user", env.SMTPUser)
	env.SMTPPass = h.effective("smtp_pass", env.SMTPPass)
	env.SMTPFrom = h.effective("smtp_from", env.SMTPFrom)
	env.SMTPTLSMode = h.effective("smtp_tls", env.SMTPTLSMode)
	insecure := h.effective("smtp_insecure_tls", strconv.FormatBool(env.SMTPInsecureTLS))
	env.SMTPInsecureTLS = strings.EqualFold(insecure, "true") || insecure == "1"

	data := settingsData{
		PageData:    h.Shell(w, r, "Settings", "settings"),
		SettingsEnv: env,
		Origins:     origins,
		Error:       msg,
	}
	h.Render(w, "settings.html", data)
}

// SaveSettings validates and stores the instance settings. The reset icon
// button next to a field posts "reset_<key>", deleting that row so the
// environment applies again.
func (h *SettingsHandler) SaveSettings(w http.ResponseWriter, r *http.Request) {
	for _, key := range settingKeys {
		if r.PostFormValue("reset_"+key) != "" {
			if err := h.Store.DeleteSetting(key); err != nil {
				h.render(w, r, "Could not reset setting: "+err.Error())
				return
			}
			continue
		}
		value := r.PostFormValue(key)

		switch key {
		case "cors_origins":
			// Each row is its own input; reject a bad row rather than silently
			// dropping it, then store the canonical list.
			for _, o := range r.PostForm[key] {
				o = strings.TrimSpace(o)
				if o != "" && len(urlsafe.CORSOrigins(o)) == 0 {
					h.render(w, r, "Each origin must be a full http(s) URL, e.g. https://example.com.")
					return
				}
			}
			value = strings.Join(urlsafe.CORSOrigins(strings.Join(r.PostForm[key], ",")), ",")
		case "smtp_port":
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if value != "" && (err != nil || n < 1 || n > 65535) {
				h.render(w, r, "SMTP port must be between 1 and 65535.")
				return
			}
		case "smtp_tls":
			if value == "" {
				value = "auto"
			}
			switch value {
			case "auto", "none", "starttls", "implicit":
			default:
				h.render(w, r, "SMTP TLS mode must be auto, none, starttls or implicit.")
				return
			}
		case "smtp_insecure_tls":
			value = strconv.FormatBool(r.PostFormValue(key) != "")
		}

		if err := h.Store.SetSetting(key, value); err != nil {
			h.render(w, r, "Could not save setting: "+err.Error())
			return
		}
	}
	flash.Set(w, h.SecretKey, "success", "Settings saved. Changes take effect on the next submission.")
	http.Redirect(w, r, "/admin/settings", http.StatusFound)
}

// Package manifest defines the document each plugin publishes about itself.
package manifest

import (
	"errors"
	"fmt"
	specmetrics "kigumi.sadman.xyz/kigumi/spec/metrics"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/naming"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// Manifest describes a plugin: identity, capabilities, mount, UI and config schema.
type Manifest struct {
	APIVersion  string `yaml:"apiVersion" json:"apiVersion"`
	Name        string `yaml:"name" json:"name"`
	Version     string `yaml:"version" json:"version"`
	Description string `yaml:"description" json:"description,omitempty"`
	// Title names the plugin for people where kigumi lists plugins, such as
	// API docs and API token forms, when it has no nav label.
	Title    string   `yaml:"title" json:"title,omitempty"`
	Provides []string `yaml:"provides" json:"provides,omitempty"`
	Requires []string `yaml:"requires" json:"requires,omitempty"`
	Optional []string `yaml:"optional" json:"optional,omitempty"`
	// WhenDown is, by capability the plugin requires or uses, what it does
	// for people while the capability's providers are down: one of the
	// WhenDown constants. Core shows it to admins; the plugin does it.
	WhenDown map[string]string `yaml:"whenDown" json:"whenDown,omitempty"`
	Mount    string            `yaml:"mount" json:"mount,omitempty"`
	Runtime  Runtime           `yaml:"runtime" json:"runtime"`
	UI       *UI               `yaml:"ui" json:"ui,omitempty"`
	Auth     *Auth             `yaml:"auth" json:"auth,omitempty"`
	API      *API              `yaml:"api" json:"api,omitempty"`
	// Public paths under the mount are served to anyone, without a user and
	// with only a few headers passed either way, like the ui.v1 assets. One
	// ending in / covers everything below it. They are for static files that
	// sandboxed frames, which have no cookies, load (UI extensions).
	Public []string `yaml:"public" json:"public,omitempty"`
	// Permissions are the permission.v1 permissions the plugin checks, so
	// a permission provider can list what there is to grant. They grant
	// nothing.
	Permissions []Permission `yaml:"permissions" json:"permissions,omitempty"`
	// Delegation is, by capability the plugin requires or uses, the
	// contract permissions (x-kigumi-permissions) it takes for a person
	// when it calls the capability for them: core withholds the
	// contract's others on the identity it hands the provider. A
	// capability left out keeps all of them.
	Delegation map[string][]string `yaml:"delegation" json:"delegation,omitempty"`
	// Notifications are the topics the plugin sends notifications on
	// (notify.v1), so a notifications provider can take them only on
	// those and let users choose how they hear of each.
	Notifications []NotificationTopic `yaml:"notifications" json:"notifications,omitempty"`
	// Events are the event types the plugin publishes through core's
	// event hub and the ones it watches.
	Events *Events `yaml:"events" json:"events,omitempty"`
	// Audit is what the plugin records in core's audit trail.
	Audit *Audit `yaml:"audit" json:"audit,omitempty"`
	// Badges are the badges the plugin serves as a badge.v1 provider, so
	// an item may show one by its plugin/id.
	Badges []Badge `yaml:"badges" json:"badges,omitempty"`
	// Replaced is the keys the manifest no longer takes, kept only to
	// refuse them: read silently as unknown keys, they would turn off
	// what they asked for.
	Replaced replaced `yaml:",inline" json:"-"`
	// Database says the plugin keeps records in a database: core then gives
	// it a place in the PostgreSQL one, when kigumi.yml has it.
	Database bool `yaml:"database" json:"database,omitempty"`
	// Telemetry is what the plugin tells core of itself.
	Telemetry    *Telemetry     `yaml:"telemetry" json:"telemetry,omitempty"`
	ConfigSchema map[string]any `yaml:"configSchema" json:"configSchema,omitempty"`
}

// Badge is a badge a badge.v1 provider serves.
type Badge struct {
	// ID names it within the plugin: plugin/id in config.
	ID string `yaml:"id" json:"id"`
	// Scope is what it is about: BadgeEntity, one entity, for an entity
	// page's tab, or BadgeGlobal, the user, for a sidebar item.
	Scope string `yaml:"scope" json:"scope"`
	// Title says what it counts or says, for those who place it.
	Title string `yaml:"title" json:"title"`
}

// The scopes of a badge.
const (
	BadgeEntity = "entity"
	BadgeGlobal = "global"
)

// BadgeCapability is the capability a plugin that declares badges
// provides.
const BadgeCapability = "badge.v1"

const maxBadges = 16

// Badge is the plugin's badge id, if it declares one.
func (m *Manifest) Badge(id string) (Badge, bool) {
	for _, b := range m.Badges {
		if b.ID == id {
			return b, true
		}
	}
	return Badge{}, false
}

// Telemetry is what a plugin tells core of itself.
type Telemetry struct {
	// Metrics says the plugin serves Prometheus metrics, in the text
	// format, at GET /_kigumi/metrics. Core adds them to its own
	// /_kigumi/metrics, each labelled with the plugin's name.
	Metrics *TelemetryMetrics `yaml:"metrics" json:"metrics,omitempty"`
}

// TelemetryMetrics is how the plugin's metrics are named.
type TelemetryMetrics struct {
	// Prefix starts the names of the plugin's own metrics, before _;
	// without one, the name it is configured as with - as _. A plugin
	// that may run under another name says its own, so its names stay the
	// same. Core drops a name that is neither the plugin's nor a shared
	// family's (see spec/metrics).
	Prefix string `yaml:"prefix" json:"prefix,omitempty"`
}

// replaced are the keys the manifest took once, with what took their
// place.
type replaced struct {
	Metrics any `yaml:"metrics,omitempty"` // telemetry.metrics
}

// ServesMetrics says the plugin serves metrics: it has telemetry.metrics.
func (m *Manifest) ServesMetrics() bool {
	return m.Telemetry != nil && m.Telemetry.Metrics != nil
}

// OwnMetrics is the prefix of the plugin's own metrics, before _, when it
// is configured as name.
func (m *Manifest) OwnMetrics(name string) string {
	p := ""
	if m.Telemetry != nil && m.Telemetry.Metrics != nil {
		p = m.Telemetry.Metrics.Prefix
	}
	return specmetrics.Prefix(name, p)
}

// NotificationTopic is one kind of notification a plugin sends, such as
// auth-token's token-expiring.
type NotificationTopic struct {
	// ID names the topic within the plugin; the plugin's name and the ID
	// name it everywhere.
	ID          string `yaml:"id" json:"id"`
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description" json:"description"`
	// Required topics are ones users cannot turn off, such as a warning
	// that their credentials leaked.
	Required bool `yaml:"required" json:"required,omitempty"`
}

// Permission is one permission a plugin checks.
type Permission struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
	// Resource is the type of resource the plugin checks it on, "" for a
	// global permission.
	Resource string `yaml:"resource" json:"resource,omitempty"`
	// Implies are the plugin's other permissions, on the same resource,
	// that anyone granted it holds too, such as read under manage.
	Implies []string `yaml:"implies" json:"implies,omitempty"`
}

// impliesCycle is a circle of implies among perms, as "a → b → a", or "".
func impliesCycle(perms []Permission) string {
	implies := map[string][]string{}
	for _, p := range perms {
		implies[p.Name] = p.Implies
	}
	state := map[string]int{} // 1 on the path, 2 done
	var path []string
	var visit func(string) string
	visit = func(n string) string {
		switch state[n] {
		case 1:
			i := slices.Index(path, n)
			return strings.Join(append(slices.Clone(path[i:]), n), " → ")
		case 2:
			return ""
		}
		state[n] = 1
		path = append(path, n)
		for _, x := range implies[n] {
			if c := visit(x); c != "" {
				return c
			}
		}
		path = path[:len(path)-1]
		state[n] = 2
		return ""
	}
	for _, p := range perms {
		if c := visit(p.Name); c != "" {
			return c
		}
	}
	return ""
}

// Runtime lists what the plugin needs from its host.
type Runtime struct {
	LocalFS bool `yaml:"localFs" json:"localFs"`
}

// UI describes the plugin's web UI.
type UI struct {
	Entry string `yaml:"entry" json:"entry"`
	Nav   *Nav   `yaml:"nav" json:"nav,omitempty"`
	// Logout is the path under mount that signs the user out on POST. Only
	// auth.v1 providers' values are used, by /_kigumi/me.
	Logout string `yaml:"logout" json:"logout,omitempty"`
	// Menu are links the plugin adds to the user menu, such as a page of
	// the user's own settings. /_kigumi/me lists those the user may see.
	Menu []MenuItem `yaml:"menu" json:"menu,omitempty"`
	// Header are items the plugin adds to the shell's top bar, such as a
	// bell. /_kigumi/me lists those the user may see; the shell's operator
	// chooses which show.
	Header []HeaderItem `yaml:"header" json:"header,omitempty"`
}

// HeaderItem is an icon in the top bar that links to a page of the plugin.
type HeaderItem struct {
	// ID names the item within the plugin, for the shell's config.
	ID    string `yaml:"id" json:"id"`
	Label string `yaml:"label" json:"label"`
	// Path is the page, under the plugin's mount.
	Path string `yaml:"path" json:"path"`
	// Icon names one of the shell's icons; the label is its tooltip.
	Icon  string `yaml:"icon" json:"icon"`
	Order int    `yaml:"order" json:"order,omitempty"`
	// Permission, when set, is a global permission of the plugin's own a
	// user must hold to see the item, as for a menu link.
	Permission string `yaml:"permission" json:"permission,omitempty"`
	// Panel names a capability the plugin provides that a shell may draw
	// as a dropdown under the item, such as inbox.v1. Core passes it on
	// and gives it no meaning; a shell that does not know it shows a link.
	Panel string `yaml:"panel" json:"panel,omitempty"`
	// Badge is the plugin's own global badge the item shows, by id.
	Badge string `yaml:"badge" json:"badge,omitempty"`
}

// MenuItem is a link in the user menu to a page of the plugin.
type MenuItem struct {
	Label string `yaml:"label" json:"label"`
	// Path is the page, under the plugin's mount.
	Path string `yaml:"path" json:"path"`
	// Section is where in the menu the link goes: MenuAccount (the default)
	// for the user's own settings, MenuAdmin for administration, MenuHelp
	// for help. Guests see help links only.
	Section string `yaml:"section" json:"section,omitempty"`
	// Icon names one of the shell's icons, as a nav icon does.
	Icon string `yaml:"icon" json:"icon,omitempty"`
	// Order places the link in its section; lower comes first, ties by
	// label.
	Order int `yaml:"order" json:"order,omitempty"`
	// Permission, when set, is a global permission of the plugin's own
	// (listed in permissions) a user must hold to see the link. Without a
	// permission.v1 provider nobody holds it.
	Permission string `yaml:"permission" json:"permission,omitempty"`
	// AnyPermission, instead of Permission, shows the link to holders of
	// any of these global permissions of the plugin's own, such as the
	// read permissions of an administration page's tabs.
	AnyPermission []string `yaml:"anyPermission" json:"anyPermission,omitempty"`
}

// Permissions answers the permissions any of which shows the link; none
// when it is for everyone.
func (it MenuItem) Permissions() []string {
	if it.Permission != "" {
		return []string{it.Permission}
	}
	return it.AnyPermission
}

// User menu sections.
const (
	MenuAccount = "account"
	MenuAdmin   = "admin"
	MenuHelp    = "help"
)

// MenuSections are the user menu's sections, in the order the menu shows
// them.
var MenuSections = []string{MenuAccount, MenuAdmin, MenuHelp}

const (
	maxMenuItems   = 8
	maxMenuLabel   = 40
	maxHeaderItems = 2
)

// headerID is a header item's id within its plugin.
var headerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Core's own global permissions. A plugin's menu link may ask for one, as
// for an admin page of core's data the plugin shows.
const (
	// CoreSessionsManage lets a user see and end other users' sessions.
	CoreSessionsManage = "core.sessions.manage"
	// CoreEventsWatch lets a user see every event on the event hub, with
	// its data, and who watches.
	CoreEventsWatch = "core.events.watch"
	// CoreStatusRead lets a user see every plugin's status in detail:
	// conditions, errors, restarts and circuit breakers.
	CoreStatusRead = "core.status.read"
	// CorePluginsRestart lets a user restart a plugin core runs.
	CorePluginsRestart = "core.plugins.restart"
	// CoreConfigReload lets a user have core read kigumi.yml again.
	CoreConfigReload = "core.config.reload"
	// CoreAuditHoldRead lets a user see the legal holds on the audit
	// trail; CoreAuditHoldManage, also place and release them.
	CoreAuditHoldRead   = "core.audit.hold.read"
	CoreAuditHoldManage = "core.audit.hold.manage"
)

// CorePermissions are core's own global permissions.
var CorePermissions = []string{CoreSessionsManage, CoreEventsWatch, CoreStatusRead, CorePluginsRestart, CoreConfigReload, CoreAuditHoldRead, CoreAuditHoldManage}

// topicID is a notification topic's id within its plugin.
var topicID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// menuIcon is an icon's name, as the shell knows its icons.
var menuIcon = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// API describes the plugin's HTTP API for API docs.
type API struct {
	// OpenAPI is the path of the plugin's OpenAPI document under its API
	// prefix (/api<mount>). Its paths are relative to that prefix.
	OpenAPI string `yaml:"openapi" json:"openapi,omitempty"`
}

// maxPublic bounds public.
const maxPublic = 8

const (
	maxPermissions     = 64
	maxAnyPermission   = 8
	maxPermDescription = 200

	maxTopics      = 32
	maxTopicTitle  = 60
	maxTopicDetail = 200

	maxTitle = 40
)

// IsPublic reports whether rel, a path below the mount, is one of the
// public paths.
func (m *Manifest) IsPublic(rel string) bool {
	for _, p := range m.Public {
		if rel == p || strings.HasSuffix(p, "/") && strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}

// AuthCapability is the capability whose providers must, and others must not,
// have an auth section.
const AuthCapability = "auth.v1"

// What a plugin does while a capability it calls is down (Manifest.WhenDown).
const (
	WhenDownRefuse = "refuse" // what needs it answers an error
	WhenDownStale  = "stale"  // it goes on with what it last read
	WhenDownHide   = "hide"   // what comes from it is left out, the rest works
)

// Auth describes how an auth.v1 provider takes part in login and in routing
// authentication.
type Auth struct {
	// Label names the provider on the login chooser.
	Label string `yaml:"label" json:"label"`
	// Icon is the chooser's icon for the provider, named as a nav icon.
	Icon string `yaml:"icon" json:"icon,omitempty"`
	// Cookies are the session cookies the provider sets. Core asks the
	// provider about requests carrying one of them and strips them from
	// requests to every other plugin.
	Cookies []string `yaml:"cookies" json:"cookies,omitempty"`
	// BearerPrefixes are how the bearer tokens the provider makes start,
	// such as kgm_. Core asks only it about one of them, so another provider
	// that is down does not matter. Empty, it takes no bearer tokens; nil,
	// it is asked about any Authorization header no provider claims.
	BearerPrefixes *[]string `yaml:"bearerPrefixes" json:"bearerPrefixes,omitempty"`
	// Basic is set when the provider takes a user name and password
	// (Authorization: Basic): core asks only such providers about one.
	Basic bool `yaml:"basic" json:"basic,omitempty"`
	// Anonymous providers are also asked about requests no other provider
	// recognised.
	Anonymous bool `yaml:"anonymous" json:"anonymous,omitempty"`
	// Sessions is SessionsCore when the provider hands each sign-in to core,
	// which keeps the session; empty when the provider keeps its own.
	Sessions string `yaml:"sessions" json:"sessions,omitempty"`
	// Revalidate, with Sessions core, is how often core asks the provider
	// whether a session still stands (auth.v1 session), as a Go duration;
	// empty, never.
	Revalidate string `yaml:"revalidate" json:"revalidate,omitempty"`
	// Logout, with Sessions core, has core tell the provider when a user
	// signs out (auth.v1 logout), so it can end the sign-in at its identity
	// provider too.
	Logout bool `yaml:"logout" json:"logout,omitempty"`
	// Lookup has the provider answer auth.v1 user: who a user it signed in
	// is now, so delegated credentials such as API tokens follow their
	// owner's groups and stop when the owner is gone.
	Lookup bool `yaml:"lookup" json:"lookup,omitempty"`
	// Reauth, with Sessions core, says the provider's sign-in page honours
	// reauth=1: it asks the user to prove again who they are (a password,
	// OpenID Connect prompt=login), for actions that ask for a recent
	// sign-in, and hands over when they did (authTime).
	Reauth bool `yaml:"reauth" json:"reauth,omitempty"`
	// ServiceAccounts says the provider may answer with service accounts
	// (serviceaccount:<namespace>/<name>), such as for their API tokens.
	// Core takes each account's groups and name from its ServiceAccount
	// entity, never from the provider. At most one provider may, and not
	// one that signs people in to sessions core keeps.
	ServiceAccounts bool `yaml:"serviceAccounts" json:"serviceAccounts,omitempty"`
	// Login, when false, says ui.entry is no sign-in page: the provider only
	// authenticates requests, such as with API tokens, and its pages are
	// for signed-in users. Unset means true.
	Login *bool `yaml:"login" json:"login,omitempty"`
}

// ServiceAccounts reports whether the provider m describes may hand over
// service accounts.
func (m *Manifest) ServiceAccounts() bool {
	return m != nil && m.Auth != nil && m.Auth.ServiceAccounts && !m.CoreSessions()
}

// Reauth reports whether the provider can ask a user to sign in again.
func (m *Manifest) Reauth() bool { return m.CoreSessions() && m.Auth.Reauth }

// SignIn reports whether the auth provider's ui.entry is a sign-in page.
func (m *Manifest) SignIn() bool {
	return (m.Auth == nil || m.Auth.Login == nil || *m.Auth.Login) && m.UI != nil && m.UI.Entry != ""
}

// Bounds of auth.revalidate.
const (
	minRevalidate = 10 * time.Second
	maxRevalidate = 24 * time.Hour
)

// SessionsCore is the auth.sessions of a provider whose sessions core keeps.
const SessionsCore = "core"

// CoreSessions reports whether core keeps the sessions of the provider m
// describes.
func (m *Manifest) CoreSessions() bool {
	return m != nil && m.Auth != nil && m.Auth.Sessions == SessionsCore
}

// RevalidateEvery is how often core asks the provider m describes whether a
// session still stands; zero, never.
func (m *Manifest) RevalidateEvery() time.Duration {
	if !m.CoreSessions() {
		return 0
	}
	d, _ := time.ParseDuration(m.Auth.Revalidate)
	return d
}

const (
	maxAuthLabel      = 64
	maxAuthCookies    = 8
	maxBearerPrefixes = 8
)

// cookieName matches an RFC 6265 cookie-name: an RFC 2616 token.
var cookieName = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
var bearerPrefix = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

// Nav describes the plugin's navigation entry.
type Nav struct {
	Label string `yaml:"label" json:"label"`
	Icon  string `yaml:"icon" json:"icon,omitempty"`
	Order int    `yaml:"order" json:"order"`
	// Badge is the plugin's own global badge the item shows by default,
	// by id; the shell's operator may show another, or none.
	Badge string `yaml:"badge" json:"badge,omitempty"`
}

// Parse decodes a manifest from YAML or JSON (JSON is valid YAML). Unknown keys
// are ignored. A ui block without an entry gets the default entry "/".
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.UI != nil && m.UI.Entry == "" {
		m.UI.Entry = "/"
	}
	return &m, nil
}

// LoadFile reads and parses a manifest file.
func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("load manifest: %w", err)
	}
	m, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// DefaultMount returns Mount, or "/"+Name when Mount is empty.
func (m *Manifest) DefaultMount() string {
	if m.Mount != "" {
		return m.Mount
	}
	return "/" + m.Name
}

// Validate checks the manifest and returns every problem found, one per line.
func (m *Manifest) Validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if m.APIVersion != "kigumi/v1" {
		add("apiVersion: must be %q, got %q", "kigumi/v1", m.APIVersion)
	}
	if !naming.PluginName.MatchString(m.Name) {
		add("name: must match %s", naming.PluginName)
	} else if m.Name == naming.ReservedPluginName {
		add("name: %q is reserved for core", m.Name)
	}
	if m.Version == "" {
		add("version: is required")
	}
	if n := utf8.RuneCountInString(m.Title); n > maxTitle || strings.TrimSpace(m.Title) != m.Title {
		add("title: must be at most %d characters, without leading or trailing space", maxTitle)
	}

	provided := map[string]bool{}
	for i, c := range m.Provides {
		if !naming.Capability.MatchString(c) {
			add("provides[%d]: must match %s", i, naming.Capability)
		}
		if provided[c] {
			add("provides[%d]: duplicate capability %q", i, c)
		}
		provided[c] = true
	}
	for i, c := range m.Requires {
		if !naming.Capability.MatchString(c) {
			add("requires[%d]: must match %s", i, naming.Capability)
		}
		if provided[c] && !apispec.ManyProviders(c) {
			add("requires[%d]: %q is in both provides and requires: only a many-provider capability may be both", i, c)
		}
	}
	optional := map[string]bool{}
	for i, c := range m.Optional {
		if !naming.Capability.MatchString(c) {
			add("optional[%d]: must match %s", i, naming.Capability)
		}
		if optional[c] {
			add("optional[%d]: duplicate capability %q", i, c)
		}
		optional[c] = true
		if slices.Contains(m.Requires, c) {
			add("optional[%d]: %q is in both requires and optional", i, c)
		}
		if provided[c] && !apispec.ManyProviders(c) {
			add("optional[%d]: %q is in both provides and optional: only a many-provider capability may be both", i, c)
		}
	}

	for _, c := range slices.Sorted(maps.Keys(m.WhenDown)) {
		v := m.WhenDown[c]
		switch {
		case !slices.Contains(m.Requires, c) && !optional[c]:
			add("whenDown.%s: not a capability the plugin requires or uses", c)
		case !slices.Contains([]string{WhenDownRefuse, WhenDownStale, WhenDownHide}, v):
			add("whenDown.%s: must be %s, %s or %s, got %q", c, WhenDownRefuse, WhenDownStale, WhenDownHide, v)
		case c == "permission.v1" && v != WhenDownRefuse:
			add("whenDown.%s: must be %s: what can't be checked is not allowed", c, WhenDownRefuse)
		}
	}

	if m.Mount != "" {
		if msg := naming.CheckMount(m.Mount); msg != "" {
			add("mount: %s", msg)
		}
	}

	if m.UI != nil {
		if !strings.HasPrefix(m.UI.Entry, "/") {
			add("ui.entry: must start with /")
		}
		if l := m.UI.Logout; l != "" {
			if msg := checkSubpath(l); msg != "" {
				add("ui.logout: %s", msg)
			}
		}
		if m.UI.Nav != nil && m.UI.Nav.Label == "" {
			add("ui.nav.label: is required")
		}
		if m.UI.Nav != nil && m.UI.Nav.Badge != "" {
			if b, ok := m.Badge(m.UI.Nav.Badge); !ok || b.Scope != BadgeGlobal {
				add("ui.nav.badge: must be the id of one of the plugin's global badges")
			}
		}
		if len(m.UI.Menu) > maxMenuItems {
			add("ui.menu: at most %d items", maxMenuItems)
		}
		for i, it := range m.UI.Menu {
			if n := utf8.RuneCountInString(it.Label); n == 0 || n > maxMenuLabel || strings.TrimSpace(it.Label) != it.Label {
				add("ui.menu[%d].label: must be 1 to %d characters, without leading or trailing space", i, maxMenuLabel)
			}
			if msg := checkSubpath(it.Path); msg != "" {
				add("ui.menu[%d].path: %s", i, msg)
			}
			if it.Section != "" && !slices.Contains(MenuSections, it.Section) {
				add("ui.menu[%d].section: must be one of %s", i, strings.Join(MenuSections, ", "))
			}
			if it.Icon != "" && !menuIcon.MatchString(it.Icon) {
				add("ui.menu[%d].icon: must match %s", i, menuIcon)
			}
			global := func(name string) bool {
				return slices.Contains(CorePermissions, name) || slices.ContainsFunc(m.Permissions, func(p Permission) bool { return p.Name == name && p.Resource == "" })
			}
			if it.Permission != "" && !global(it.Permission) {
				add("ui.menu[%d].permission: must be a global permission listed in permissions, or one of core's (%s)", i, strings.Join(CorePermissions, ", "))
			}
			switch {
			case it.AnyPermission == nil:
			case it.Permission != "":
				add("ui.menu[%d]: set permission or anyPermission, not both", i)
			case len(it.AnyPermission) == 0 || len(it.AnyPermission) > maxAnyPermission:
				add("ui.menu[%d].anyPermission: must have 1 to %d permissions", i, maxAnyPermission)
			default:
				for j, p := range it.AnyPermission {
					if !global(p) {
						add("ui.menu[%d].anyPermission[%d]: must be a global permission listed in permissions, or one of core's (%s)", i, j, strings.Join(CorePermissions, ", "))
					} else if slices.Index(it.AnyPermission, p) < j {
						add("ui.menu[%d].anyPermission[%d]: duplicate permission %q", i, j, p)
					}
				}
			}
		}
		if len(m.UI.Header) > maxHeaderItems {
			add("ui.header: at most %d items", maxHeaderItems)
		}
		for i, it := range m.UI.Header {
			if !headerID.MatchString(it.ID) {
				add("ui.header[%d].id: must match %s", i, headerID)
			} else if slices.IndexFunc(m.UI.Header, func(o HeaderItem) bool { return o.ID == it.ID }) < i {
				add("ui.header[%d].id: duplicate item %q", i, it.ID)
			}
			if n := utf8.RuneCountInString(it.Label); n == 0 || n > maxMenuLabel || strings.TrimSpace(it.Label) != it.Label {
				add("ui.header[%d].label: must be 1 to %d characters, without leading or trailing space", i, maxMenuLabel)
			}
			if msg := checkSubpath(it.Path); msg != "" {
				add("ui.header[%d].path: %s", i, msg)
			}
			if !menuIcon.MatchString(it.Icon) {
				add("ui.header[%d].icon: is required and must match %s", i, menuIcon)
			}
			if it.Permission != "" && !slices.ContainsFunc(m.Permissions, func(p Permission) bool {
				return p.Name == it.Permission && p.Resource == ""
			}) {
				add("ui.header[%d].permission: must be a global permission listed in permissions", i)
			}
			if it.Panel != "" && !slices.Contains(m.Provides, it.Panel) {
				add("ui.header[%d].panel: must be a capability the plugin provides", i)
			}
			if it.Badge != "" {
				if b, ok := m.Badge(it.Badge); !ok || b.Scope != BadgeGlobal {
					add("ui.header[%d].badge: must be the id of one of the plugin's global badges", i)
				}
			}
		}
	}

	if len(m.Badges) > 0 && !slices.Contains(m.Provides, BadgeCapability) {
		add("badges: the plugin must provide %s to declare badges", BadgeCapability)
	}
	if len(m.Badges) > maxBadges {
		add("badges: at most %d", maxBadges)
	}
	for i, b := range m.Badges {
		if !headerID.MatchString(b.ID) {
			add("badges[%d].id: must match %s", i, headerID)
		} else if slices.IndexFunc(m.Badges, func(o Badge) bool { return o.ID == b.ID }) < i {
			add("badges[%d].id: duplicate badge %q", i, b.ID)
		}
		if b.Scope != BadgeEntity && b.Scope != BadgeGlobal {
			add("badges[%d].scope: must be %s or %s", i, BadgeEntity, BadgeGlobal)
		}
		if n := utf8.RuneCountInString(b.Title); n == 0 || n > maxMenuLabel || strings.TrimSpace(b.Title) != b.Title {
			add("badges[%d].title: must be 1 to %d characters, without leading or trailing space", i, maxMenuLabel)
		}
	}

	if len(m.Public) > maxPublic {
		add("public: at most %d paths", maxPublic)
	}
	for i, p := range m.Public {
		if msg := checkPublic(p); msg != "" {
			add("public[%d]: %s", i, msg)
		}
	}

	if len(m.Permissions) > maxPermissions {
		add("permissions: at most %d", maxPermissions)
	}
	for i, p := range m.Permissions {
		if !naming.DeclaredPermission.MatchString(p.Name) {
			add("permissions[%d].name: must be <area>.<resource>.<verb>, such as catalog.entity.read (%s)", i, naming.DeclaredPermission)
		} else if slices.IndexFunc(m.Permissions, func(q Permission) bool { return q.Name == p.Name }) < i {
			add("permissions[%d].name: duplicate permission %q", i, p.Name)
		}
		if n := utf8.RuneCountInString(p.Description); n < 1 || n > maxPermDescription {
			add("permissions[%d].description: must be 1 to %d characters", i, maxPermDescription)
		}
		if p.Resource != "" && !naming.ResourceType.MatchString(p.Resource) {
			add("permissions[%d].resource: must match %s", i, naming.ResourceType)
		}
		// A permission is its owner's: the plugin's own are named for it,
		// and those every provider of a capability checks are its
		// contract's, so two plugins never mean different things by one name.
		if c, ok := apispec.ContractPermission(p.Name); ok {
			add("permissions[%d].name: %s is %s's, declared by its contract (x-kigumi-permissions): providers check it without declaring it", i, p.Name, c.Capability)
		} else if area, _, _ := strings.Cut(p.Name, "."); area == "core" || area == "plugin" {
			add("permissions[%d].name: %s. permissions are core's", i, area)
		} else if naming.DeclaredPermission.MatchString(p.Name) && !strings.HasPrefix(p.Name, m.Name+".") {
			add("permissions[%d].name: must start with %s., the plugin's name: a permission is its owner's", i, m.Name)
		}
		for j, x := range p.Implies {
			q := slices.IndexFunc(m.Permissions, func(o Permission) bool { return o.Name == x })
			switch {
			case x == p.Name || q < 0:
				add("permissions[%d].implies[%d]: %q is not another of the plugin's permissions", i, j, x)
			case m.Permissions[q].Resource != p.Resource:
				add("permissions[%d].implies[%d]: %s is on another resource", i, j, x)
			}
		}
	}
	if cycle := impliesCycle(m.Permissions); cycle != "" {
		add("permissions: implies goes round in a circle: %s", cycle)
	}

	for _, c := range slices.Sorted(maps.Keys(m.Delegation)) {
		if !slices.Contains(m.Requires, c) && !slices.Contains(m.Optional, c) {
			add("delegation.%s: not a capability the plugin requires or uses", c)
			continue
		}
		owned := apispec.ContractPermissions(c)
		for i, p := range m.Delegation[c] {
			switch {
			case !slices.ContainsFunc(owned, func(o apispec.Permission) bool { return o.Name == p }):
				add("delegation.%s[%d]: %q is not one of %s's permissions (x-kigumi-permissions)", c, i, p, c)
			case slices.Index(m.Delegation[c], p) < i:
				add("delegation.%s[%d]: duplicate permission %q", c, i, p)
			}
		}
	}

	if len(m.Notifications) > maxTopics {
		add("notifications: at most %d", maxTopics)
	}
	for i, t := range m.Notifications {
		if !topicID.MatchString(t.ID) {
			add("notifications[%d].id: must match %s", i, topicID)
		} else if slices.IndexFunc(m.Notifications, func(u NotificationTopic) bool { return u.ID == t.ID }) < i {
			add("notifications[%d].id: duplicate topic %q", i, t.ID)
		}
		if n := utf8.RuneCountInString(t.Title); n < 1 || n > maxTopicTitle {
			add("notifications[%d].title: must be 1 to %d characters", i, maxTopicTitle)
		}
		if n := utf8.RuneCountInString(t.Description); n < 1 || n > maxTopicDetail {
			add("notifications[%d].description: must be 1 to %d characters", i, maxTopicDetail)
		}
	}

	if m.Events != nil {
		m.Events.validate(m.Name, m.Provides, m.Permissions, add)
	}
	if m.Audit != nil {
		m.Audit.validate(m.Name, add)
	}

	if m.API != nil {
		if msg := checkSubpath(m.API.OpenAPI); msg != "" {
			add("api.openapi: %s", msg)
		}
	}

	switch {
	case m.Auth == nil && provided[AuthCapability]:
		add("auth: is required for %s providers", AuthCapability)
	case m.Auth != nil && !provided[AuthCapability]:
		add("auth: is only allowed for %s providers", AuthCapability)
	case m.Auth != nil:
		if n := utf8.RuneCountInString(m.Auth.Label); n < 1 || n > maxAuthLabel {
			add("auth.label: must be 1 to %d characters", maxAuthLabel)
		}
		if len(m.Auth.Cookies) > maxAuthCookies {
			add("auth.cookies: at most %d cookie names", maxAuthCookies)
		}
		if ps := m.Auth.BearerPrefixes; ps != nil {
			if len(*ps) > maxBearerPrefixes {
				add("auth.bearerPrefixes: at most %d", maxBearerPrefixes)
			}
			for i, p := range *ps {
				if !bearerPrefix.MatchString(p) {
					add("auth.bearerPrefixes[%d]: must be 3 to 32 letters, digits, '_', '-' or '.', got %q", i, p)
				}
			}
		}
		if m.Auth.Sessions != "" && m.Auth.Sessions != SessionsCore {
			add("auth.sessions: must be %q or left out", SessionsCore)
		}
		if m.Auth.Sessions == SessionsCore && !m.SignIn() {
			add("auth.sessions: core needs a sign-in page (ui.entry, and auth.login not false)")
		}
		if r := m.Auth.Revalidate; r != "" {
			d, err := time.ParseDuration(r)
			switch {
			case m.Auth.Sessions != SessionsCore:
				add("auth.revalidate: is only for auth.sessions: core")
			case err != nil || d < minRevalidate || d > maxRevalidate:
				add("auth.revalidate: must be a Go duration from %s to %s, got %q", minRevalidate, maxRevalidate, r)
			}
		}
		if m.Auth.Logout && m.Auth.Sessions != SessionsCore {
			add("auth.logout: is only for auth.sessions: core")
		}
		if m.Auth.ServiceAccounts && m.Auth.Sessions == SessionsCore {
			add("auth.serviceAccounts: a provider that signs people in to sessions core keeps cannot hand over service accounts")
		}
		for i, c := range m.Auth.Cookies {
			if !cookieName.MatchString(c) {
				add("auth.cookies[%d]: %q is not a valid cookie name", i, c)
			} else if slices.Index(m.Auth.Cookies, c) < i {
				add("auth.cookies[%d]: duplicate cookie name %q", i, c)
			}
		}
	}

	if m.Replaced.Metrics != nil {
		add("metrics: replaced by telemetry.metrics; say telemetry: {metrics: {}} instead")
	}
	if t := m.Telemetry; t != nil && t.Metrics != nil && t.Metrics.Prefix != "" {
		if err := specmetrics.CheckPrefix(t.Metrics.Prefix); err != nil {
			add("telemetry.metrics.prefix: %v", err)
		}
	}

	if m.ConfigSchema != nil {
		if _, _, err := m.schema(); err != nil {
			add("configSchema: %v", err)
		}
	}

	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

// checkPublic checks a public path: a subpath other than the mount itself,
// so a plugin cannot make its whole UI public by accident.
func checkPublic(p string) string {
	q := strings.TrimSuffix(p, "/")
	if q == "" || q == "/" {
		return "must name a path below the mount"
	}
	return checkSubpath(q)
}

// checkSubpath checks a path under a plugin's mount or API prefix and returns
// what is wrong with it, or "".
func checkSubpath(p string) string {
	switch {
	case !strings.HasPrefix(p, "/"):
		return "must start with /"
	case strings.ContainsAny(p, "?#"):
		return "must not contain ? or #"
	case p != "/" && slices.ContainsFunc(strings.Split(p[1:], "/"), func(seg string) bool {
		return seg == "" || seg == "." || seg == ".."
	}):
		return "must not contain empty or dot segments"
	}
	return ""
}

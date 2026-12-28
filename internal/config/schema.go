package config

import (
	"slices"

	"kigumi.sadman.xyz/kigumi/internal/naming"
)

// SchemaID is the $id of the kigumi.yml JSON Schema.
const SchemaID = "https://kigumi.sadman.xyz/schemas/kigumi.yml.json"

// Schema is the JSON Schema of kigumi.yml, for editors and CI: every key
// core reads, described, with each plugin's config an open object. kigumi
// schema adds each plugin's configSchema (see WithPluginConfigs). It checks
// shape only; Parse also checks what a schema cannot, such as unique names
// and mounts.
func Schema() map[string]any {
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	enum := func(desc string, def string, values ...string) map[string]any {
		return map[string]any{"type": "string", "enum": values, "default": def, "description": desc}
	}
	duration := func(desc, def string) map[string]any {
		return map[string]any{"type": "string", "default": def, "description": desc + ", as a Go duration of at least 1m, such as " + def}
	}
	object := func(desc string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "description": desc, "properties": props}
	}
	level := enum("debug, info, warn or error", LogInfo, LogDebug, LogInfo, LogWarn, LogError)
	limit := func(desc string, def int) map[string]any {
		return object(desc, map[string]any{
			"perMinute": map[string]any{"type": "integer", "minimum": 0, "maximum": maxPerMinute, "default": def,
				"description": "Requests a minute on average; 0 is no limit"},
			"burst": map[string]any{"type": "integer", "minimum": 1, "maximum": maxBurst,
				"description": "Requests at once; default a quarter of perMinute"},
		})
	}

	plugin := object("A plugin core runs (run) or reaches (url)", map[string]any{
		"name": map[string]any{"type": "string", "pattern": naming.PluginName.String(),
			"description": "Unique; must equal the manifest's name, and is the default mount (/<name>)"},
		"title": map[string]any{"type": "string", "minLength": 1, "maxLength": maxTitle,
			"description": "Its name for people wherever core names it, such as in the providers of a capability and the API docs; default its nav label, else its manifest's title. Tells two of one plugin apart, such as Dagu (prod) and Dagu (staging)"},
		"run":       str("Managed plugin: path of the executable core starts and supervises, relative to this file. Exactly one of run and url"),
		"url":       map[string]any{"type": "string", "pattern": "^https?://", "description": "External plugin: its http(s) URL. Exactly one of run and url"},
		"token":     str("External plugins only, required with url unless tokenFile is set: the bearer token core sends to the plugin, such as ${PLUGIN_TOKEN}"),
		"tokenFile": str("External plugins only, in place of token: a file holding the bearer token core sends to the plugin, such as a mounted secret; relative to this file, read when core starts"),
		"database": object("Where this plugin keeps its records, when not as the database setting says", map[string]any{
			"urlFile":        str("A file holding a PostgreSQL URL for this plugin alone, user and password included, such as on a server apart. Managed plugins only: an external one gets KIGUMI_DATABASE_URL_FILE where it runs. Relative to this file"),
			"maxConnections": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "description": "The most connections each replica of this plugin opens; default database.maxConnections"},
		}),
		"dev": object("How kigumi dev builds this managed plugin, when it doesn't find out itself; nothing else reads it", map[string]any{
			"dir":   str("The folder of the plugin's source, relative to this file: watched for changes, and where build runs. Required with dev"),
			"build": str("The shell command that builds the plugin, such as npm run build; default make build or go build, whichever fits, else none: the plugin is only restarted"),
		}),
		"trustRoot": map[string]any{"type": "boolean", "default": false,
			"description": "Confirms the plugin is in the trust root: it provides auth.v1, permission.v1 or catalog.v1, so its calls are not scoped by policy. Required on every such plugin and refused on any other"},
		"delegation": map[string]any{"type": "object",
			"description":          "Narrows the manifest's delegation: by capability the plugin requires or uses, the contract permissions it takes for a person when it calls the capability for them; core withholds the contract's others. Only narrows",
			"propertyNames":        map[string]any{"pattern": naming.Capability.String()},
			"additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": naming.DeclaredPermission.String()}}},
		"mount": str("Where the plugin's pages and /api<mount> are served; default the manifest's mount, else /<name>. Starts with /, not under /api, /_kigumi or /_cap"),
		"requires": map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": naming.Capability.String()},
			"description": "Capabilities added to the manifest's requires, such as catalog.v1, so the plugin starts after their providers"},
		"manifest": str("Path of a copy of the plugin's manifest (what it prints with --manifest), relative to this file, for kigumi validate and kigumi schema when no plugin.yml is next to a binary, as for external plugins; core warns at boot when the running plugin's differs"),
		"sharedFs": map[string]any{"type": "boolean", "default": false,
			"description": "External plugins only: allow a plugin whose manifest says runtime.localFs, as it shares core's filesystem"},
		"isolation": enum("How other plugins' pages embed this plugin's UI extensions: kit and frame sandboxed, native with the user's whole session (only for plugins you trust as much as core)",
			IsolationKit, IsolationKit, IsolationFrame, IsolationNative),
		"nav": object("Changes the plugin's entry in the navigation", map[string]any{
			"label":  map[string]any{"type": "string", "minLength": 1, "maxLength": maxNavLabel, "description": "Its name in the navigation"},
			"icon":   map[string]any{"type": "string", "pattern": navIcon.String(), "description": "One of the shell's icons"},
			"order":  map[string]any{"type": "integer", "description": "Position in the navigation; lower comes first, ties by label"},
			"hidden": map[string]any{"type": "boolean", "default": false, "description": "Leave the entry out; its pages stay reachable. Not with label, icon or order"},
			"badge": map[string]any{"type": "string", "pattern": "^(none|[a-z0-9][a-z0-9-]*/[a-z][a-z0-9-]{0,31})$",
				"description": "The badge.v1 badge the entry shows in place of the plugin's own: plugin/id of a global badge any configured plugin declares, or none"},
		}),
		"serviceAccount": map[string]any{"type": "string", "maxLength": 200,
			"description": "A service account (a name, or serviceaccount:default/<name>) the plugin may act as when no user is asking: it may get that account's identity from core, and no other's. The account's policies say what it may do"},
		"assumeServiceAccounts": map[string]any{"type": "boolean", "default": false,
			"description": "Let the plugin also get the identity of each service account whose ServiceAccount entity names it in spec.assumableBy, such as the workflows plugin starting Workflow triggers' runs as the account each trigger names. The account's owner team says yes in the entity, the operator here: it takes both"},
		"exportEvents": map[string]any{"type": "boolean", "default": false,
			"description": "Let the plugin hear every event of a type that may leave kigumi (an event type's export), with its data, to deliver it outside, such as notify-webhook to the webhooks teams subscribe. It still delivers each only to whoever holds the type's permission on its entities"},
		"identity": object("Auth plugins only: how core names the users and groups this plugin signs in", map[string]any{
			"prefix": map[string]any{"type": "string", "pattern": IdentityPrefix.String(),
				"description": "Put before every user and group name the plugin hands over, as <prefix>.<name>, so they can never be taken for another auth plugin's. Set it on a plugin whose users are not the main directory's, such as partners signing in with Google"},
		}),
		"telemetry": object("This plugin's own telemetry", map[string]any{
			"log": object("Managed plugins only: this plugin's own logging", map[string]any{
				"level": level,
			}),
			"metrics": object("This plugin's metrics, when its manifest has telemetry.metrics", map[string]any{
				"enabled":   map[string]any{"type": "boolean", "default": true, "description": "false stops core reading them, as for a plugin whose series grow without bound"},
				"maxSeries": map[string]any{"type": "integer", "minimum": 1, "maximum": MaxPluginSeries, "default": DefaultPluginSeries, "description": "The most series core takes from the plugin each scrape; the rest are dropped and counted in kigumi_plugin_scrape_dropped_total{reason=\"limit\"}"},
			}),
			"tracing": object("Managed plugins only: this plugin's own spans, while telemetry.tracing is on", map[string]any{
				"enabled":     map[string]any{"type": "boolean", "default": true, "description": "false gives the plugin none of the OTEL_* settings that send its spans to the collector"},
				"sampleRatio": map[string]any{"type": "number", "minimum": 0, "maximum": 1, "description": "The share of the traces the plugin starts itself, such as its background work, that it keeps; default telemetry.tracing.sampleRatio. A trace core started keeps core's choice"},
			}),
		}),
		"env": map[string]any{"type": "object",
			"description":          "Managed plugins only: environment variables for the plugin, over the OTEL_* ones core sets, such as OTEL_EXPORTER_OTLP_HEADERS: ${PLUGIN_OTLP_HEADERS} or OTEL_SDK_DISABLED: \"true\". KIGUMI_* are core's. Take secrets from core's environment with ${NAME}",
			"propertyNames":        map[string]any{"pattern": EnvName.String(), "not": map[string]any{"pattern": "^KIGUMI_"}},
			"additionalProperties": map[string]any{"type": "string"}},
		"config": map[string]any{"type": "object",
			"description": "The plugin's options, checked against its manifest's configSchema; see the plugin's README"},
	})
	plugin["required"] = []string{"name"}
	plugin["oneOf"] = []any{
		map[string]any{"required": []string{"run"}},
		map[string]any{"required": []string{"url"}, "oneOf": []any{map[string]any{"required": []string{"token"}}, map[string]any{"required": []string{"tokenFile"}}}},
	}

	picker := object("A named picker", map[string]any{
		"source": map[string]any{"type": "string", "pattern": `^[a-z][a-z0-9-]{0,62}/[a-z0-9][a-z0-9-]{0,62}$`,
			"description": "The picker.v1 picker that answers it, <plugin>/<id>, such as catalog/entity"},
		"params": map[string]any{"type": "object",
			"description":   "The picker's parameters: each a string, or a list of strings any of which may match",
			"propertyNames": map[string]any{"pattern": pickerParam.String(), "not": map[string]any{"enum": []string{"q", "limit"}}},
			"additionalProperties": map[string]any{"anyOf": []any{
				map[string]any{"type": "string", "minLength": 1, "maxLength": maxPickerValue},
				map[string]any{"type": "array", "minItems": 1, "maxItems": maxPickerValues,
					"items": map[string]any{"type": "string", "minLength": 1, "maxLength": maxPickerValue, "pattern": "^[^,]*$"}},
			}}},
	})
	picker["required"] = []string{"source"}

	return allowEnvRefs(map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  SchemaID,
		"title":                "kigumi.yml",
		"description":          "kigumi core configuration; see docs/configuration.md",
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"apiVersion", "plugins"},
		"properties": map[string]any{
			"apiVersion": map[string]any{"const": "kigumi/v1", "description": "Must be kigumi/v1"},
			"timezone": map[string]any{"type": "string", "default": "UTC", "examples": []string{"Europe/Berlin", "Asia/Tokyo"},
				"description": "IANA time zone for times written as text for people when no person's or group's zone applies, such as in status messages and notifications. A zone name, not an offset, so daylight saving time follows its rules. API, audit and event times stay UTC, and schedules keep their own zone"},
			"server": object("Core server settings", map[string]any{
				"listen":        str("host:port to serve on; default :8080"),
				"baseUrl":       str("Core's public URL, for links and redirects, passed to managed plugins as KIGUMI_BASE_URL; default http://localhost:<listen port>"),
				"dataDir":       str("Parent of each managed plugin's data directory, relative to this file; default data"),
				"contractCheck": enum("Hold plugins' answers to their contracts: off, warn (log and count) or enforce (also replace the answer with 502)", ContractOff, ContractOff, ContractWarn, ContractEnforce),
				"rateLimit": object("How often users and browsers may call core; over a limit core answers 429 rate_limited with Retry-After", map[string]any{
					"user":      limit("Each signed-in user, and each API token, on its own", 1200),
					"anonymous": limit("Callers nobody signed in, guests included, by address; behind a proxy, set trustedProxies, or core cannot tell callers apart and leaves them unlimited", 300),
					"webhook":   limit("Webhooks sent straight to kigumi, such as a git host's to the scm plugin, by address: hosts send many, signed, from few addresses, so they are limited apart from other callers nobody signed in", 3000),
				}),
				"trustedProxies": map[string]any{"type": "array", "maxItems": 100, "default": []string{},
					"description": "Addresses or CIDR ranges of the proxies in front of core, such as an ingress or load balancer: core believes their X-Forwarded-For to tell where a request came from, for sessions, API tokens' last use and the anonymous rate limit",
					"items":       map[string]any{"type": "string", "minLength": 1}},
				"hideVersion": map[string]any{"type": "boolean", "default": false,
					"description": "Keep core's version from users: /_kigumi/me, and so the UI, leave it out. Without it, signed-in users who are not guests get it; guests and anyone not signed in never do. Admins with core.status.read still see it in /_kigumi/status"},
				"events": object("Core's event hub: plugins publish events through it and plugins and browsers watch them, resuming from the latest window after a reconnect", map[string]any{
					"retention":   duration("How long an event stays in the window watchers resume from; 1m to 24h. A watcher further behind relists", "15m"),
					"maxEvents":   map[string]any{"type": "integer", "minimum": 1000, "maximum": 10000000, "default": 50000, "description": "The most events the window holds, in core's memory"},
					"publishRate": limit("How fast each plugin may publish events; over it core answers 429 rate_limited with Retry-After. Burst at least 500, a whole publish", 60000),
				}),
			}),
			"database": object("The PostgreSQL database core and plugins keep their records in, each in a schema and with a login of its own. Without it each plugin has a SQLite file in its data directory", map[string]any{
				"url":            str("The server and database, such as postgres://db.example.com:5432/kigumi, with no user or password. A remote server's certificate is checked unless sslmode says otherwise; sslrootcert names its CA"),
				"keyFile":        str("A file holding the key plugins' passwords are derived from, at least 32 characters, the same for every replica of core; relative to this file"),
				"adminUrlFile":   str("A file holding the URL of a user with CREATEROLE, and CREATE on the database: core then makes each schema and login as it starts. Without it, run kigumi db setup. Relative to this file"),
				"rolePrefix":     map[string]any{"type": "string", "pattern": DatabaseRolePrefix.String(), "default": "kigumi_", "description": "Starts the name of every schema and role, for several kigumis on one server"},
				"migrate":        enum("When plugins change their schema for a new version: auto, as they start, or manual, when kigumi db migrate is run", DatabaseMigrateAuto, DatabaseMigrateAuto, DatabaseMigrateManual),
				"maxConnections": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "default": 10, "description": "The most connections each replica of a plugin opens"},
			}),
			"auth": object("Authentication settings", map[string]any{
				"users":        enum("auth: the identity as the auth plugin returns it; catalog: groups and profile from the catalog User entity", "auth", "auth", "catalog"),
				"unknownUsers": enum("With users: catalog, a user without a User entity: deny treats them as not signed in; claims lets them in as their auth plugin describes them, with the groups it hands over", "deny", "deny", "claims"),
				"sessions": object("The sign-in sessions core keeps for auth plugins with auth.sessions: core", map[string]any{
					"idleTimeout":  duration("A session not used for this long ends; no longer than maxAge", "8h"),
					"maxAge":       duration("A session ends this long after sign-in", "168h"),
					"maxPerUser":   map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "default": 20, "description": "A user's oldest sessions end beyond this many"},
					"recentSignIn": duration("How long after a user proved who they are a sign-in counts as recent, for actions that ask for one, such as making an API token; 1m to 24h. Plugins get it as the identity's recentSignIn", "15m"),
				}),
				"credentials": object("Delegated credentials, such as API tokens, which act as a user who signed in earlier", map[string]any{
					"ownerMaxIdle": duration("A credential stops working when its owner was neither seen signed in nor confirmed by their auth plugin for this long; 0 is never", "720h"),
					"ownerRefresh": duration("Ask the owner's auth plugin who they are now when core's knowledge is older; no longer than ownerMaxIdle", "1h"),
				}),
			}),
			"permissions": object("Authorization settings", map[string]any{
				"pluginAccess": map[string]any{"type": "boolean", "description": "Check plugin.access with the permission.v1 provider before each plugin and when building the nav; default on when a plugin provides permission.v1"},
				"required":     map[string]any{"type": "boolean", "default": false, "description": "Refuse to start without a permission.v1 provider"},
				"delegation": enum("What a plugin calling a capability for a person takes of the contract's permissions when neither its manifest nor plugins[].delegation names the capability: all of them, or none (declared). Use declared in production, so a plugin gets only what it declares",
					DelegationAll, DelegationAll, DelegationDeclared),
			}),
			"audit": object("Core's audit trail: who did what, kept in a log on disk, each event chained to the one before and signed every so often", map[string]any{
				"enabled":              map[string]any{"type": "boolean", "default": true, "description": "Turn the trail off with false; on by default"},
				"dir":                  map[string]any{"type": "string", "minLength": 1, "description": "Where the log is kept, one directory per instance; default <dataDir>/audit. Put it on a volume of its own. Relative to the config file"},
				"instance":             map[string]any{"type": "string", "pattern": `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`, "description": "This core's name among its replicas, its own chain of events; default the host name. Two cores must never share one"},
				"onFailure":            enum("What an action that must be recorded does when the log cannot take its event: refuse it (503 audit_unavailable), or continue unrecorded and count it", AuditRefuse, AuditRefuse, AuditContinue),
				"segmentSize":          map[string]any{"type": "string", "pattern": `^[0-9]+([KMGkmg](i?[Bb])?)?$`, "default": "64MB", "description": "Start a new file of the log past this size, 1MB to 100GB"},
				"maxSize":              map[string]any{"type": "string", "pattern": `^[0-9]+([KMGkmg](i?[Bb])?)?$`, "description": "The most the log may hold, at least twice segmentSize; past it the log takes no events, as onFailure says. None by default"},
				"signingKeyFile":       map[string]any{"type": "string", "minLength": 1, "description": "The Ed25519 key, PKCS #8 PEM, that signs the checkpoints, such as a mounted secret; default one core makes in dir. Relative to the config file"},
				"sourceIp":             enum("How much of a caller's address events hold: full, truncated (its /24 or /48, so it names a network, not a person) or off, which leaves out the user agent too", AuditSourceFull, AuditSourceFull, AuditSourceTruncated, AuditSourceOff),
				"sensitivePermissions": map[string]any{"type": "array", "items": map[string]any{"type": "string", "pattern": `^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`}, "uniqueItems": true, "description": "Permissions whose granted checks are recorded too, such as core.sessions.manage; every denial is. None by default"},
				"sinks": map[string]any{"type": "array", "description": "Plugins, providers of audit-sink.v1, that keep the log somewhere else as well, such as object storage or a SIEM; core sends nothing to a provider not named here. None by default",
					"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"plugin"}, "properties": map[string]any{
						"plugin":    map[string]any{"type": "string", "minLength": 1, "description": "The plugin, by its name in plugins"},
						"maxDelay":  map[string]any{"type": "string", "description": "How long the sink may go without taking an event, 1m to 24h: past it, actions that must be recorded are refused (with onFailure refuse). Unset, never"},
						"batchWait": map[string]any{"type": "string", "description": "How long to wait for more events before sending a smaller batch, up to 15m, such as for object storage that keeps each batch as an object; default at once"},
					}}},
				"retentionDays": map[string]any{"type": "integer", "minimum": 1, "maximum": 36500, "description": "Delete the log's oldest files once their events are older than this many days, every sink has taken them and a checkpoint signs them; core records each deletion in the log. Unset, the log keeps everything"},
				"checkpoint": object("How often core signs its log", map[string]any{
					"every":    map[string]any{"type": "integer", "minimum": 1, "maximum": 1000000, "default": 1000, "description": "Sign after so many events"},
					"interval": duration("Sign after so long when events were written, 10s to 24h", "5m"),
				}),
			}),
			"telemetry": object("What core tells of itself and of its plugins: its logs, metrics and spans", map[string]any{
				"endpoint": map[string]any{"type": "string", "format": "uri", "description": "The OpenTelemetry collector's OTLP/HTTP base URL, such as http://otel-collector:4318, for the logs (log.otlp), metrics (metrics.otlp) and spans (tracing) that go there and name no endpoint of their own; it turns tracing on unless tracing.enabled is false. Its credentials go in OTEL_EXPORTER_OTLP_HEADERS"},
				"log": object("Core's log lines, and plugins' through it: stderr always, and a file and an access log if set", map[string]any{
					"level":  level,
					"format": enum("How stderr's lines are written: json, one object per line, or text, easier to read in a terminal", LogJSON, LogJSON, LogText),
					"schema": enum("What stderr's lines' fields are named: otel, OpenTelemetry's semantic conventions, or ecs, the Elastic Common Schema; with either format", SchemaOTel, SchemaOTel, SchemaECS),
					"file": object("A log file core writes as well as stderr, plugins' lines included, for an agent such as Filebeat; kill -HUP opens it again after logrotate moved it", map[string]any{
						"path":     map[string]any{"type": "string", "minLength": 1, "description": "The file, created with mode 0640 if need be; its directory must exist. Relative to the config file"},
						"format":   enum("json, one object per line, or text; whatever telemetry.log.format is", LogJSON, LogJSON, LogText),
						"schema":   enum("otel, OpenTelemetry's field names, or ecs, the Elastic Common Schema's, for Filebeat and Elasticsearch to take as they are; whatever telemetry.log.schema is", SchemaOTel, SchemaOTel, SchemaECS),
						"maxSize":  map[string]any{"type": "string", "pattern": `^[0-9]+([KMGkmg](i?[Bb])?)?$`, "description": "Rotate the file when it would pass this size, such as 100MB (K, M and G are powers of 1024), 1MB to 100GB; none by default, for logrotate to rotate it"},
						"maxFiles": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "default": 10, "description": "How many rotated files to keep, as <path>.1 (newest) to <path>.<maxFiles>; needs maxSize"},
					}),
					"access": object("The access log: a line for each request core takes, with who made it, from where, its route, status, size and duration", map[string]any{
						"mode": enum("all requests, errors (answers of 400 and up) or off; health checks and metrics scrapes are logged at debug", AccessAll, AccessAll, AccessErrors, AccessOff),
						"file": map[string]any{"type": "string", "minLength": 1, "description": "A file of the access lines alone, as nginx's access.log, formatted and rotated as telemetry.log.file says; else they go with the rest of the log. Relative to the config file"},
					}),
					"otlp": object("Send the lines, plugins' and the access lines included, to an OpenTelemetry collector over OTLP/HTTP as well as to stderr and the files; on when set. They wait in a queue of 2048 lines, the oldest dropped when it is full and counted, so a collector that is down never holds core up", map[string]any{
						"enabled":  map[string]any{"type": "boolean", "default": true, "description": "false stops sending them, leaving the rest as it is"},
						"endpoint": map[string]any{"type": "string", "format": "uri", "description": "The collector's OTLP/HTTP base URL; the lines go to its /v1/logs. Default telemetry.endpoint, else OTEL_EXPORTER_OTLP_LOGS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT"},
					}),
				}),
				"metrics": object("Who may read core's Prometheus metrics; with neither key set they are open at /_kigumi/metrics to anyone who reaches core", map[string]any{
					"listen":    map[string]any{"type": "string", "minLength": 1, "description": "A host:port of its own serving /metrics and /_kigumi/metrics only, such as 127.0.0.1:9100 for a scraper on the same host or :9100 for every interface; core's own listener then has no metrics"},
					"tokenFile": map[string]any{"type": "string", "minLength": 1, "description": "A file holding the bearer token, at least 16 characters, a scraper must send; relative to the config file"},
					"otlp": object("Send the metrics, plugins' included, to an OpenTelemetry collector over OTLP/HTTP as well as serving them to scrapers; on when set", map[string]any{
						"enabled":  map[string]any{"type": "boolean", "default": true, "description": "false stops sending them, leaving the scrape as it is"},
						"endpoint": map[string]any{"type": "string", "format": "uri", "description": "The collector's OTLP/HTTP base URL; the metrics go to its /v1/metrics. Default telemetry.endpoint, else OTEL_EXPORTER_OTLP_METRICS_ENDPOINT or OTEL_EXPORTER_OTLP_ENDPOINT"},
						"interval": duration("How often they are sent, 10s to 1h", "60s"),
					}),
				}),
				"tracing": object("OpenTelemetry spans of each request core serves and each call it makes to a plugin, over OTLP/HTTP; on when endpoint, telemetry.endpoint, OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set", map[string]any{
					"enabled":       map[string]any{"type": "boolean", "default": true, "description": "false keeps tracing off whatever endpoint is set, as when telemetry.endpoint is there for logs or metrics alone"},
					"endpoint":      map[string]any{"type": "string", "format": "uri", "description": "The collector's OTLP/HTTP base URL, such as http://otel-collector:4318; spans go to its /v1/traces. Default telemetry.endpoint. Its credentials go in OTEL_EXPORTER_OTLP_HEADERS"},
					"sampleRatio":   map[string]any{"type": "number", "minimum": 0, "maximum": 1, "default": 1, "description": "The share of new traces kept; a trace a plugin started keeps that plugin's choice"},
					"trustIncoming": map[string]any{"type": "boolean", "default": false, "description": "Continue the trace a caller sends (traceparent), as behind a gateway that traces; by default only plugins' are, and anyone else's starts a new trace linked to theirs"},
				}),
				"browser": object("Real user monitoring: the UI's pages send their web vitals, script errors and, for a share of page loads, spans to core, which counts them as metrics and sends them on over OTLP/HTTP; on when set. Browsers that send Global Privacy Control send nothing", map[string]any{
					"enabled":     map[string]any{"type": "boolean", "default": true, "description": "false stops it, leaving the rest as it is"},
					"endpoint":    map[string]any{"type": "string", "format": "uri", "description": "The collector's OTLP/HTTP base URL; the pages' spans go to its /v1/traces and their errors and vitals to its /v1/logs. Default telemetry.endpoint, else OTEL_EXPORTER_OTLP_ENDPOINT; with none, core only counts them"},
					"sampleRatio": map[string]any{"type": "number", "minimum": 0, "maximum": 1, "default": DefaultBrowserSampleRatio, "description": "The share of page loads whose spans are sent, and whose calls continue in core's trace; web vitals and errors are sent for every page"},
					"guests":      map[string]any{"type": "boolean", "default": false, "description": "Guests' pages send them too; by default only signed-in users' do"},
					"rate":        limit("How often each user's pages may send, on top of server.rateLimit", 60),
				}),
			}),
			"plugins": map[string]any{"type": "array", "minItems": 1, "items": plugin,
				"description": "The plugins, at least one of them an auth plugin (auth.v1); configured and started in dependency order"},
			"pickers": map[string]any{"type": "object",
				"description":          "Named pickers pages ask for by role, such as user; unset, user, group and serviceaccount are the catalog's entity picker",
				"propertyNames":        map[string]any{"pattern": pickerID.String()},
				"additionalProperties": picker},
		},
	})
}

// WithPluginConfigs returns schema with each plugin's config checked against
// its configSchema: configSchemas maps a plugin's configured name to its
// manifest's configSchema.
func WithPluginConfigs(schema map[string]any, configSchemas map[string]map[string]any) map[string]any {
	plugins := schema["properties"].(map[string]any)["plugins"].(map[string]any)
	item := plugins["items"].(map[string]any)
	var rules []any
	for _, name := range sortedKeys(configSchemas) {
		rules = append(rules, map[string]any{
			"if":   map[string]any{"properties": map[string]any{"name": map[string]any{"const": name}}, "required": []string{"name"}},
			"then": map[string]any{"properties": map[string]any{"config": allowEnvRefs(configSchemas[name])}},
		})
	}
	if len(rules) > 0 {
		item["allOf"] = rules
	}
	return schema
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// envRefSchema is a string that is only ${NAME} references, which core
// replaces from its environment before checking the value.
var envRefSchema = map[string]any{"type": "string", "pattern": `^(\$\{[^}]*\})+$`, "$comment": envRefComment}

const envRefComment = "a ${NAME} reference, replaced from core's environment"

// allowEnvRefs lets every string with an enum, pattern or format in schema
// also be a ${NAME} reference, as core expands them in every string value.
// It changes schema in place and returns it.
func allowEnvRefs(schema map[string]any) map[string]any {
	var walk func(s map[string]any) map[string]any
	walk = func(s map[string]any) map[string]any {
		if s["$comment"] == envRefComment {
			return s // walked already: schemas share parts
		}
		for _, k := range []string{"properties", "patternProperties", "$defs"} {
			if m, ok := s[k].(map[string]any); ok {
				for name, v := range m {
					if sub, ok := v.(map[string]any); ok {
						m[name] = walk(sub)
					}
				}
			}
		}
		for _, k := range []string{"items", "additionalProperties", "if", "then", "else", "not"} {
			if sub, ok := s[k].(map[string]any); ok {
				s[k] = walk(sub)
			}
		}
		for _, k := range []string{"anyOf", "oneOf", "allOf"} {
			if alts, ok := s[k].([]any); ok {
				for i, a := range alts {
					if sub, ok := a.(map[string]any); ok {
						alts[i] = walk(sub)
					}
				}
			}
		}
		t, typed := s["type"].(string)
		if t == "string" || !typed && s["type"] == nil && stringEnum(s["enum"]) {
			_, enum := s["enum"]
			_, pattern := s["pattern"]
			_, format := s["format"]
			if enum || pattern || format {
				out := map[string]any{"anyOf": []any{s, envRefSchema}, "$comment": envRefComment}
				for _, k := range []string{"description", "default"} {
					if v, ok := s[k]; ok {
						out[k] = v
					}
				}
				return out
			}
		}
		return s
	}
	return walk(schema)
}

// stringEnum reports whether enum is a list of strings only.
func stringEnum(enum any) bool {
	var n int
	switch vs := enum.(type) {
	case []string:
		n = len(vs)
	case []any:
		for _, v := range vs {
			if _, ok := v.(string); !ok {
				return false
			}
		}
		n = len(vs)
	}
	return n > 0
}

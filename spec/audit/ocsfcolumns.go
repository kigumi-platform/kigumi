package audit

import (
	"cmp"
	"slices"
)

// OCSFColumn is an attribute ToOCSF writes, as a column of a columnar copy
// such as Parquet: what it holds and how it nests.
type OCSFColumn struct {
	Name string
	// Type is string, integer (32 bits), long (64 bits), object (of
	// Columns) or map (of strings to strings: unmapped, whose kigumi is
	// the event as core wrote it).
	Type string
	// Required columns are in every event of the class.
	Required bool
	// List columns hold a list of their type.
	List    bool
	Columns []OCSFColumn
}

func col(name, typ string, cols ...OCSFColumn) OCSFColumn {
	return OCSFColumn{Name: name, Type: typ, Columns: cols}
}

func required(c OCSFColumn) OCSFColumn { c.Required = true; return c }

func list(c OCSFColumn) OCSFColumn { c.List = true; return c }

func obj(name string, cols ...OCSFColumn) OCSFColumn { return col(name, "object", cols...) }

func str(name string) OCSFColumn { return col(name, "string") }

func integer(name string) OCSFColumn { return col(name, "integer") }

func long(name string) OCSFColumn { return col(name, "long") }

var (
	userColumn = obj("user", str("uid"), str("type"), integer("type_id"), str("name"),
		list(obj("groups", str("uid"))), str("credential_uid"))

	// commonColumns are what ToOCSF writes in every class.
	commonColumns = []OCSFColumn{
		required(integer("class_uid")), str("class_name"), required(integer("category_uid")), str("category_name"),
		required(integer("activity_id")), str("activity_name"), required(long("type_uid")), str("type_name"),
		required(long("time")), required(integer("severity_id")), str("severity"),
		integer("status_id"), str("status"), str("status_code"), str("status_detail"),
		// integer in OCSF 1.1, long from 1.2: long holds both.
		long("duration"),
		required(obj("metadata", required(str("version")),
			required(obj("product", str("name"), required(str("vendor_name")), str("uid"), obj("feature", str("name")))),
			str("uid"), str("event_code"), integer("sequence"), str("log_name"), str("correlation_uid"))),
		obj("actor", userColumn,
			obj("session", str("uid"), str("credential_uid"), str("uuid")),
			obj("idp", str("name"), str("uid")),
			str("invoked_by")),
		col("unmapped", "map"),
	}

	// classColumns are the class's own, by attribute ToOCSF writes.
	classColumns = map[string]OCSFColumn{
		"api":              obj("api", required(str("operation")), obj("request", str("uid")), obj("service", str("name"))),
		"user":             userColumn,
		"service":          obj("service", str("name"), str("uid")),
		"session":          obj("session", str("uid")),
		"auth_protocol":    str("auth_protocol"),
		"auth_protocol_id": integer("auth_protocol_id"),
		"src_endpoint":     obj("src_endpoint", str("ip")),
		"http_request":     obj("http_request", str("uid"), str("http_method"), obj("url", str("path")), str("user_agent")),
		"resources": list(obj("resources", str("type"), str("uid"), str("name"), str("namespace"),
			list(str("labels")), obj("owner", str("uid")))),
	}
)

// OCSFColumns are the columns of events ToOCSF writes as OCSF class uid,
// sorted by name: the same for every event of the class, so each copy of
// a class has one schema. Nil for a class ToOCSF does not write.
func OCSFColumns(uid int) []OCSFColumn {
	for _, c := range []ocsfClass{accountChangeClass, authenticationClass, apiActivityClass} {
		if c.uid != uid {
			continue
		}
		cols := slices.Clone(commonColumns)
		for attr := range c.attrs {
			cc := classColumns[attr]
			if attr == "auth_protocol" {
				cols = append(cols, classColumns["auth_protocol_id"])
			}
			if attr == "api" || attr == "src_endpoint" && c.uid == apiActivityClass.uid {
				// API Activity requires them, and ToOCSF always writes
				// them: an endpoint with no address is named unknown.
				cc.Required = true
				if attr == "src_endpoint" {
					cc.Columns = append(slices.Clone(cc.Columns), str("name"))
				}
			}
			cols = append(cols, cc)
		}
		slices.SortFunc(cols, func(a, b OCSFColumn) int { return cmp.Compare(a.Name, b.Name) })
		return cols
	}
	return nil
}

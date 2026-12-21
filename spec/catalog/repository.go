package catalog

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// RepositoryTypes are what spec.type of a Repository may be, as
// kinds/repository.yml names them.
var RepositoryTypes = []string{"git", "oci", "helm"}

// repositoriesField is the ref field of a kind's spec.repositories.
const repositoriesField = "repositories[].repository"

// scpURL is git's scp-like SSH form, [user@]host:path, as in
// git@github.com:acme/payments.git.
var scpURL = regexp.MustCompile(`^(?:[^@/\s:]+@)?([^/\s:]+):([^/\s].*)$`)

// RepositoryIdentity answers what a repository URL names, the same
// however it is written: host/path, in lower case, without a user name, a
// port (except an oci:// one's, where it tells registries apart), .git or
// a trailing slash, and with the SSH and https forms of a host that writes
// them differently made one. https://github.com/Acme/payments.git,
// git@github.com:acme/payments and ssh://git@github.com/acme/payments are
// all github.com/acme/payments. Known forms:
//   - Bitbucket Data Center: /scm/<project>/<repo>, the page
//     /projects/<project>/repos/<repo> and a user's /users/<user>/repos/<repo>
//     (~<user>/<repo>);
//   - Azure DevOps: dev.azure.com/<org>/<project>/_git/<repo>,
//     <org>.visualstudio.com/<project>/_git/<repo> and the SSH
//     ssh.dev.azure.com:v3/<org>/<project>/<repo>, all
//     dev.azure.com/<org>/<project>/<repo>.
//
// A query or fragment is left out. A URL of a host alone, as a Helm chart
// repository may be, is the host. It is an error for what has no host or
// is not a URL a repository is cloned or pulled from.
func RepositoryIdentity(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("no URL")
	}
	var host, path string
	keepPort := false
	if scheme, rest, ok := strings.Cut(s, "://"); ok {
		switch strings.ToLower(scheme) {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		case "oci":
			keepPort = true
		default:
			return "", fmt.Errorf("%s is not a repository's scheme; want https, ssh or oci", scheme)
		}
		u, err := url.Parse(strings.ToLower(scheme) + "://" + rest)
		if err != nil {
			return "", errors.New("not a URL")
		}
		host, path = u.Host, u.Path
	} else if m := scpURL.FindStringSubmatch(s); m != nil && !looksLikeRegistryPort(m[2]) {
		host, path = m[1], m[2]
	} else {
		// A registry's host and repository, as OCI tools write them:
		// ghcr.io/acme/payments, localhost:5000/payments.
		h, p, ok := strings.Cut(s, "/")
		if !ok || !strings.ContainsAny(h, ".:") && h != "localhost" {
			return "", errors.New("not a repository URL; want https://host/path, git@host:path or oci://host/path")
		}
		host, path, keepPort = h, p, true
	}
	host = strings.ToLower(host)
	if h, _, err := net.SplitHostPort(host); err == nil && !keepPort {
		host = h
	}
	host = strings.TrimSuffix(host, ":443")
	path = strings.ToLower(strings.Trim(path, "/"))
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = strings.Trim(path[:i], "/")
	}
	path = strings.TrimSuffix(path, ".git")
	if host == "" {
		return "", errors.New("no host")
	}
	host, path = knownForms(host, path)
	if path == "" {
		return host, nil // a Helm chart repository may be a whole host
	}
	return host + "/" + path, nil
}

// looksLikeRegistryPort reports whether the part of host:rest after the
// colon starts with a port, as in localhost:5000/payments, which is a
// registry and not git's scp-like form.
func looksLikeRegistryPort(rest string) bool {
	port, _, _ := strings.Cut(rest, "/")
	if port == "" {
		return false
	}
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// knownForms makes one of the forms a host writes a repository in
// differently, by its page, its https clone URL or its SSH one.
func knownForms(host, path string) (string, string) {
	// GitLab's pages of a repository are under its path's /-/.
	if i := strings.Index(path, "/-/"); i >= 0 {
		path = path[:i]
	}
	segs := strings.Split(path, "/")
	switch {
	// A page of the repository, such as a folder's, on a host whose
	// repositories are always owner/name.
	case (host == "github.com" || host == "bitbucket.org") && len(segs) > 2:
		return host, segs[0] + "/" + strings.TrimSuffix(segs[1], ".git")
	// Azure DevOps.
	case host == "ssh.dev.azure.com" || host == "vs-ssh.visualstudio.com":
		if len(segs) == 4 && segs[0] == "v3" {
			return "dev.azure.com", strings.Join(segs[1:], "/")
		}
	case host == "dev.azure.com":
		if len(segs) == 4 && segs[2] == "_git" {
			return host, segs[0] + "/" + segs[1] + "/" + segs[3]
		}
	case strings.HasSuffix(host, ".visualstudio.com"):
		org := strings.TrimSuffix(host, ".visualstudio.com")
		if len(segs) == 3 && segs[1] == "_git" {
			return "dev.azure.com", org + "/" + segs[0] + "/" + segs[2]
		}
		if len(segs) == 4 && segs[0] == "defaultcollection" && segs[2] == "_git" {
			return "dev.azure.com", org + "/" + segs[1] + "/" + segs[3]
		}
	}
	// Bitbucket Data Center: the clone URL's scm/ and the page's
	// projects/<p>/repos/<r> or users/<u>/repos/<r>.
	switch {
	case len(segs) >= 3 && segs[0] == "scm":
		return host, strings.Join(segs[1:], "/")
	case len(segs) >= 4 && segs[0] == "projects" && segs[2] == "repos":
		return host, segs[1] + "/" + segs[3]
	case len(segs) >= 4 && segs[0] == "users" && segs[2] == "repos":
		return host, "~" + segs[1] + "/" + segs[3]
	}
	return host, path
}

// checkRepository checks a Repository's spec as the tools that use it
// read it: its type, a url of the scheme its type is reached by, and the
// fields only git has only on a git repository. A URL is never repeated
// in a problem, as one could hold a password.
func checkRepository(spec map[string]any) []string {
	var probs []string
	typ, _ := spec["type"].(string)
	known := typ == "git" || typ == "oci" || typ == "helm"
	if !known {
		probs = append(probs, "spec.type: required, one of "+KindList(RepositoryTypes)+"; tools cannot tell how to reach the repository until it is fixed")
	}
	u, _ := spec["url"].(string)
	id, err := "", error(nil)
	if u == "" {
		probs = append(probs, "spec.url: required, the URL the repository is known by")
	} else if msg := checkRepositoryURL(typ, u); msg != "" {
		probs = append(probs, "spec.url: "+msg)
	} else {
		id, err = RepositoryIdentity(u)
		switch {
		case err != nil:
			probs = append(probs, "spec.url: "+err.Error())
		case typ != "helm" && !strings.Contains(id, "/"):
			probs = append(probs, "spec.url: no path: name the repository, not only its host")
		}
	}
	if known && typ != "git" {
		for _, f := range []string{"sshUrl", "defaultBranch"} {
			if _, ok := spec[f]; ok {
				probs = append(probs, fmt.Sprintf("spec.%s: only a git repository has one; leave it out of a %s repository", f, typ))
			}
		}
		if c, _ := spec["credentials"].(map[string]any); c["webhook"] != nil {
			probs = append(probs, fmt.Sprintf("spec.credentials.webhook: only a git repository's host sends events; leave it out of a %s repository", typ))
		}
	}
	if v, ok := spec["sshUrl"]; ok && (typ == "git" || !known) {
		s, _ := v.(string)
		sid, err := RepositoryIdentity(s)
		switch {
		case !isSSHURL(s):
			probs = append(probs, "spec.sshUrl: want an SSH clone URL, such as git@github.com:acme/payments.git or ssh://git@host/acme/payments.git")
		case err != nil:
			probs = append(probs, "spec.sshUrl: "+err.Error())
		case id != "" && sid != id:
			probs = append(probs, fmt.Sprintf("spec.sshUrl: it is %s, but spec.url is %s: both must be the same repository", sid, id))
		}
	}
	return probs
}

// checkRepositoryURL says what is wrong with a Repository's url for its
// type, "" when nothing.
func checkRepositoryURL(typ, s string) string {
	scheme, _, ok := strings.Cut(s, "://")
	scheme = strings.ToLower(scheme)
	if ok {
		if u, err := url.Parse(s); err == nil && u.User != nil {
			return "no user name or password in the URL: name the credentials in spec.credentials"
		}
		if strings.ContainsAny(s, "?#") {
			return "no query or fragment: the repository's own URL"
		}
	}
	switch typ {
	case "git":
		if !ok || scheme != "https" {
			return "want the https URL of a git repository, such as https://github.com/acme/payments; an SSH one goes in spec.sshUrl"
		}
	case "helm":
		if !ok || scheme != "https" && scheme != "oci" {
			return "want the https or oci:// URL of a Helm chart repository"
		}
	case "oci":
		if !ok || scheme != "oci" {
			return "want oci:// and the registry's host and repository, such as oci://ghcr.io/acme/payments"
		}
	}
	return ""
}

// isSSHURL reports whether s is an SSH clone URL: ssh:// or git's
// scp-like user@host:path.
func isSSHURL(s string) bool {
	if scheme, _, ok := strings.Cut(s, "://"); ok {
		return strings.EqualFold(scheme, "ssh") || strings.EqualFold(scheme, "git+ssh")
	}
	m := scpURL.FindStringSubmatch(s)
	return m != nil && !looksLikeRegistryPort(m[2])
}

// checkRepositoryPaths checks the folders of spec.repositories: each
// relative to the repository's root, so it means the same to every tool
// that reads it.
func checkRepositoryPaths(spec map[string]any) []string {
	var probs []string
	for _, site := range sitesOf(spec, "repositories[].path") {
		if msg := CheckRepositoryPath(site.v); msg != "" {
			probs = append(probs, "spec."+site.at+": "+msg)
		}
	}
	return probs
}

// CheckRepositoryPath says what is wrong with a folder of a repository as
// spec.repositories names it, "" when nothing: services/payments, never
// /services, ./services, services/../x or services//payments.
func CheckRepositoryPath(v any) string {
	s, ok := v.(string)
	switch {
	case !ok:
		return "want a folder, such as services/payments"
	case s == "":
		return "empty: leave path out for the whole repository"
	case strings.HasPrefix(s, "/"):
		return "relative to the repository's root, without a leading /"
	case strings.Contains(s, `\`):
		return "folders are separated by /"
	}
	for _, seg := range strings.Split(strings.TrimSuffix(s, "/"), "/") {
		switch seg {
		case "":
			return "an empty folder name (//)"
		case ".", "..":
			return "no . or .. in it: write the folder from the repository's root"
		}
	}
	return ""
}

// RepositoryPathContains reports whether the folder dir of a repository,
// as spec.repositories names it ("" for the whole repository), holds the
// file or folder p, a path from the repository's root.
func RepositoryPathContains(dir, p string) bool {
	dir = strings.Trim(dir, "/")
	p = strings.Trim(p, "/")
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

// TestReferenceDocumentsEverything fails when docs/configuration.md misses a key the file accepts, so the two can't
// drift apart.
func TestReferenceDocumentsEverything(t *testing.T) {
	b, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, key := range yamlKeys(reflect.TypeFor[Config](), "") {
		key = normaliseKey(key)
		if !strings.Contains(doc, "`"+key+"`") {
			t.Errorf("docs/configuration.md doesn't describe `%s`", key)
		}
	}
}

// normaliseKey maps keys that share a table to the table's form: the per-signal OTLP and batch blocks, and TLS.
func normaliseKey(key string) string {
	for _, s := range []string{"traces", "logs"} {
		key = strings.Replace(key, "telemetry."+s+".otlp.", "telemetry.<signal>.otlp.", 1)
		key = strings.Replace(key, "telemetry."+s+".batch.", "telemetry.<signal>.batch.", 1)
	}
	if i := strings.Index(key, "tls."); i >= 0 && (i == 0 || key[i-1] == '.') {
		key = key[i:]
	}
	return key
}

// leafTypes are documented as one key.
var leafTypes = map[string]bool{"Duration": true, "ByteSize": true}

// yamlKeys lists the dotted keys of t's fields, as the reference writes them: lists of blocks as `key[].field`, and
// maps and leaf types as one key.
func yamlKeys(t reflect.Type, prefix string) []string {
	var out []string
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		key := prefix + name
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft.Kind() == reflect.Struct && !leafTypes[ft.Name()]:
			out = append(out, yamlKeys(ft, key+".")...)
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			out = append(out, yamlKeys(ft.Elem(), key+"[].")...)
		default:
			out = append(out, key)
		}
	}
	return out
}

var linkRE = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// TestRelativeLinksResolve fails when a relative link in the repository's markdown leads to no file or heading.
func TestRelativeLinksResolve(t *testing.T) {
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".scratch" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range linkRE.FindAllStringSubmatch(string(b), -1) {
			link := m[1]
			if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
				continue
			}
			file, anchor, _ := strings.Cut(link, "#")
			target := path
			if file != "" {
				target = filepath.Join(filepath.Dir(path), file)
			}
			tb, err := os.ReadFile(target)
			if err != nil {
				if _, serr := os.Stat(target); serr == nil && anchor == "" {
					continue // a directory
				}
				t.Errorf("%s: link %s leads to no file", path, link)
				continue
			}
			if anchor != "" && !hasHeading(string(tb), anchor) {
				t.Errorf("%s: link %s leads to no heading", path, link)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// hasHeading reports whether markdown has a heading whose GitHub anchor is anchor.
func hasHeading(md, anchor string) bool {
	for line := range strings.SplitSeq(md, "\n") {
		if !strings.HasPrefix(line, "#") {
			continue
		}
		title := strings.TrimSpace(strings.TrimLeft(line, "#"))
		if slug(title) == anchor {
			return true
		}
	}
	return false
}

func slug(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/computor-org/hackl/internal/config"
)

// Models live in llama.cpp's cache with slopcode-infra's layout, so models
// pulled by either tool are shared: <cache>/<repo_with_underscores>/**.gguf,
// plus a flat <cache>/<repo>_*.gguf fallback.

// CacheDir is a model's folder in the cache.
func CacheDir(m Model) string {
	return filepath.Join(config.ModelCacheRoot(), strings.ReplaceAll(m.Repo, "/", "_"))
}

func globRegexp(glob string) *regexp.Regexp {
	q := regexp.QuoteMeta(glob)
	q = strings.ReplaceAll(q, `\*`, ".*")
	q = strings.ReplaceAll(q, `\?`, ".")
	return regexp.MustCompile("(?i)^" + q + "$")
}

func walkGGUF(dir string) []string {
	var out []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".gguf") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func findGGUF(m Model, include string) string {
	re := globRegexp(include)
	dir := CacheDir(m)
	for _, p := range walkGGUF(dir) {
		rel, _ := filepath.Rel(dir, p)
		if re.MatchString(filepath.Base(p)) || re.MatchString(filepath.ToSlash(rel)) {
			return p
		}
	}
	prefix := strings.ReplaceAll(m.Repo, "/", "_") + "_"
	entries, _ := os.ReadDir(config.ModelCacheRoot())
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, prefix) && strings.HasSuffix(n, ".gguf") && re.MatchString(n[len(prefix):]) {
			return filepath.Join(config.ModelCacheRoot(), n)
		}
	}
	return ""
}

var shard = regexp.MustCompile(`-(\d{5})-of-(\d{5})\.gguf$`)

// SplitComplete: llama.cpp loads "-00001-of-0000N" and opens the siblings
// itself, so an interrupted download that left the first shard alone must
// not count as installed.
func SplitComplete(file string) bool {
	m := shard.FindStringSubmatch(file)
	if m == nil {
		return true
	}
	var total int
	fmt.Sscanf(m[2], "%d", &total)
	for i := 1; i <= total; i++ {
		sibling := shard.ReplaceAllString(file, fmt.Sprintf("-%05d-of-%s.gguf", i, m[2]))
		if !exists(sibling) {
			return false
		}
	}
	return true
}

// ModelPath is the model's main GGUF when it is complete.
func ModelPath(m Model) string {
	if p := findGGUF(m, m.Include); p != "" && SplitComplete(p) {
		return p
	}
	return ""
}

// MMProjPath is the vision projector, if downloaded.
func MMProjPath(m Model) string {
	if m.MMProj == "" {
		return ""
	}
	return findGGUF(m, m.MMProj)
}

// ModelFiles lists every cached file of a model.
func ModelFiles(m Model) []string {
	files := walkGGUF(CacheDir(m))
	prefix := strings.ReplaceAll(m.Repo, "/", "_") + "_"
	entries, _ := os.ReadDir(config.ModelCacheRoot())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".gguf") {
			files = append(files, filepath.Join(config.ModelCacheRoot(), e.Name()))
		}
	}
	sort.Strings(files)
	return files
}

// FolderSize sums the sizes of files below dir.
func FolderSize(dir string) int64 {
	var total int64
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// ModelSize is the bytes a model takes in the cache.
func ModelSize(m Model) int64 {
	var total int64
	for _, f := range ModelFiles(m) {
		if st, err := os.Stat(f); err == nil {
			total += st.Size()
		}
	}
	return total
}

// RemoveModel deletes a model's files and returns the bytes freed.
func RemoveModel(m Model) int64 {
	var freed int64
	for _, f := range ModelFiles(m) {
		if st, err := os.Stat(f); err == nil {
			freed += st.Size()
			os.Remove(f)
		}
	}
	os.RemoveAll(CacheDir(m))
	return freed
}

// HFEndpoint is the Hugging Face hub, overridable for mirrors.
func HFEndpoint() string {
	if e := strings.TrimSpace(os.Getenv("HF_ENDPOINT")); e != "" {
		return strings.TrimRight(e, "/")
	}
	return "https://huggingface.co"
}

func hfHeader() http.Header {
	h := http.Header{}
	if t := strings.TrimSpace(os.Getenv("HF_TOKEN")); t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	return h
}

// RepoFiles lists a Hugging Face repository's files.
func RepoFiles(ctx context.Context, repo string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", HFEndpoint()+"/api/models/"+repo, nil)
	if err != nil {
		return nil, err
	}
	req.Header = hfHeader()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Hugging Face listed no files for %s (HTTP %d)", repo, resp.StatusCode)
	}
	var info struct {
		Siblings []struct {
			Name string `json:"rfilename"`
		} `json:"siblings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}
	var files []string
	for _, s := range info.Siblings {
		files = append(files, s.Name)
	}
	return files, nil
}

// PullRepo downloads the files of repo that match one of the globs (all
// files without globs) into dir, resuming partial files.
func PullRepo(ctx context.Context, repo, dir string, globs []string, log func(string)) error {
	files, err := RepoFiles(ctx, repo)
	if err != nil {
		return err
	}
	var res []*regexp.Regexp
	for _, g := range globs {
		res = append(res, globRegexp(g))
	}
	matched := 0
	for _, f := range files {
		ok := len(res) == 0
		for _, re := range res {
			ok = ok || re.MatchString(f) || re.MatchString(filepath.Base(f))
		}
		if !ok {
			continue
		}
		matched++
		dest := filepath.Join(dir, filepath.FromSlash(f))
		if exists(dest) {
			continue
		}
		u := HFEndpoint() + "/" + repo + "/resolve/main/" + (&url.URL{Path: f}).EscapedPath()
		if err := Download(ctx, u, dest, hfHeader(), log); err != nil {
			return err
		}
	}
	if matched == 0 {
		return fmt.Errorf("no file in %s matches %s", repo, strings.Join(globs, ", "))
	}
	return nil
}

// PullModel downloads a model, and its projector when asked, into the cache.
func PullModel(ctx context.Context, m Model, withMMProj bool, log func(string)) (string, error) {
	have := ModelPath(m)
	projector := !withMMProj || m.MMProj == "" || MMProjPath(m) != ""
	if have != "" && projector {
		return have, nil
	}
	globs := []string{m.Include}
	if withMMProj && m.MMProj != "" {
		globs = append(globs, m.MMProj)
	}
	if log != nil {
		log(fmt.Sprintf("downloading %s from %s (license: %s)", m.Alias, m.Repo, m.License))
	}
	if err := PullRepo(ctx, m.Repo, CacheDir(m), globs, log); err != nil {
		return "", err
	}
	p := ModelPath(m)
	if p == "" {
		return "", fmt.Errorf("download finished but no GGUF matched %s under %s", m.Include, CacheDir(m))
	}
	if withMMProj && m.MMProj != "" && MMProjPath(m) == "" {
		return "", fmt.Errorf("download finished but no projector matched %s under %s", m.MMProj, CacheDir(m))
	}
	return p, nil
}

package config

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed defaults
var defaultsFS embed.FS

const defaultsRoot = "defaults"

// builtinRouter is the role the loader adds when the project has no
// roles/router.md; Init does not copy it, so a project adjusts the text only
// by creating its own copy.
const builtinRouter = "roles/router.md"

// projectNameToken is replaced, in the default kluzo.yaml, by the project name.
const projectNameToken = "__PROJECT_NAME__"

// githubBlock is the tracker block of the default kluzo.yaml; gitlabBlock
// replaces it for `kluzo init --tracker gitlab`; TestGitLabTracker fails when
// githubBlock drifts from the file.
const githubBlock = `tracker:
  kind: github                      # github | gitlab
  repo: OWNER/REPO                  # TODO: your repository
  auth:
    kind: github_app                # github_app | token
    app_id_env: KLUZO_GH_APP_ID
    key_file_env: KLUZO_GH_APP_KEY
    # kind: token -> token_env: KLUZO_GH_TOKEN (the default; GitLab: KLUZO_GL_TOKEN)
`

const gitlabBlock = `tracker:
  kind: gitlab                      # github | gitlab
  repo: GROUP/PROJECT               # TODO: your project (GROUP/SUBGROUP/PROJECT also works)
  # base_url: https://gitlab.example.com   # a self-managed instance; the default is gitlab.com
  auth:
    kind: token
    token_env: KLUZO_GL_TOKEN       # the default; scopes: api, write_repository
`

// ErrExists is returned by Init when it would overwrite an existing file.
var ErrExists = errors.New("already exists")

// Init writes the default configuration (kluzo.yaml, roles and flows) into
// dir, and returns the created files relative to dir. It never overwrites: if
// any target exists, nothing is written and the error wraps ErrExists.
//
// The default roles and gates are placeholders that pass validation but are
// marked TODO (docs/planning/questions.md, Q8).
func Init(dir, tracker string) ([]string, error) {
	if tracker != "github" && tracker != "gitlab" {
		return nil, fmt.Errorf("unknown tracker %q (want github or gitlab)", tracker)
	}
	name := projectName(dir)
	var files []string
	err := fs.WalkDir(defaultsFS, defaultsRoot, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.TrimPrefix(p, defaultsRoot+"/") != builtinRouter {
			files = append(files, strings.TrimPrefix(p, defaultsRoot+"/"))
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read embedded defaults: %w", err)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			return nil, fmt.Errorf("%s: %w; remove it or choose another directory", filepath.Join(dir, f), ErrExists)
		}
	}
	quoted, _ := json.Marshal(name) // a JSON string is a valid YAML scalar; Marshal of a string cannot fail
	for _, f := range files {
		data, err := defaultsFS.ReadFile(defaultsRoot + "/" + f)
		if err != nil {
			return nil, fmt.Errorf("read embedded %s: %w", f, err)
		}
		data = []byte(strings.ReplaceAll(string(data), projectNameToken, string(quoted)))
		if f == "kluzo.yaml" && tracker == "gitlab" {
			data = []byte(strings.Replace(string(data), githubBlock, gitlabBlock, 1))
		}
		target := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, fmt.Errorf("create %s: %w", filepath.Dir(target), err)
		}
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return nil, fmt.Errorf("write %s: %w", target, err)
		}
	}
	return files, nil
}

// projectName guesses the project name from the directory that holds .kluzo/.
func projectName(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "my-project"
	}
	name := filepath.Base(filepath.Dir(abs))
	if name == "." || name == string(filepath.Separator) {
		return "my-project"
	}
	return name
}

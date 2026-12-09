package gate

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/matta-kelly/crate/internal/fault"
)

// The workflows rule: in a repo crate serves, crate is the only thing that builds or checks, so GitHub never holds a
// second check that can disagree with the gate's. A run whose changes add or change a GitHub Actions workflow
// (.github/workflows/*.yml or *.yaml) that does more than publish what crate made is refused. The one shape allowed
// is publish-only: no reusable workflow, no shell of its own, and each step either actions/setup-node or a run whose
// each command is `gh release download` of a release's files (no --archive, the source) or `npm publish` of a .tgz.
// A workflow the changes delete, or leave as it is, is not read.

// workflowsDir is where GitHub reads a repo's workflows.
const workflowsDir = ".github/workflows"

type workflow struct {
	Defaults defaults               `yaml:"defaults"`
	Jobs     map[string]workflowJob `yaml:"jobs"`
}

type defaults struct {
	Run struct {
		Shell string `yaml:"shell"`
	} `yaml:"run"`
}

type workflowJob struct {
	Uses     string         `yaml:"uses"`
	Defaults defaults       `yaml:"defaults"`
	Steps    []workflowStep `yaml:"steps"`
}

type workflowStep struct {
	Uses  string `yaml:"uses"`
	Run   string `yaml:"run"`
	Shell string `yaml:"shell"`
}

// checkWorkflows refuses the changes from base to the checkout dir's HEAD when one adds or changes a workflow that is
// not publish-only.
func checkWorkflows(dir, base string) error {
	files, err := work(dir, "diff", "--name-only", "--no-renames", "--diff-filter=AM", base, "HEAD", "--", workflowsDir)
	if err != nil {
		return fmt.Errorf("the workflows the run changed: %s", firstOf(files))
	}
	for _, file := range lines(files) {
		if ext := path.Ext(file); ext != ".yml" && ext != ".yaml" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return err
		}
		if why := publishOnly(data); why != "" {
			return fault.Change(fmt.Errorf("%s does more than publish: %s. crate is the only build and check of a repo it "+
				"serves; a workflow may only publish what crate made: actions/setup-node, then gh release download of the "+
				"release's files and npm publish of a .tgz", file, why))
		}
	}
	return nil
}

// publishOnly says why the workflow data is not publish-only, or "" when it is.
func publishOnly(data []byte) string {
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		return "it is not YAML crate can read: " + err.Error()
	}
	if w.Defaults.Run.Shell != "" {
		return "it sets a shell of its own (" + w.Defaults.Run.Shell + ")"
	}
	for name, job := range w.Jobs {
		switch {
		case job.Uses != "":
			return "job " + name + " calls the workflow " + job.Uses
		case job.Defaults.Run.Shell != "":
			return "job " + name + " sets a shell of its own (" + job.Defaults.Run.Shell + ")"
		}
		for i, step := range job.Steps {
			at := fmt.Sprintf("job %s, step %d", name, i+1)
			switch {
			case step.Shell != "":
				return at + " sets a shell of its own (" + step.Shell + ")"
			case step.Uses != "" && step.Run != "":
				return at + " both uses an action and runs"
			case step.Uses != "":
				if !strings.HasPrefix(step.Uses, "actions/setup-node@") {
					return at + " uses " + step.Uses
				}
			case step.Run != "":
				if why := publishCommands(step.Run); why != "" {
					return at + " " + why
				}
			default:
				return at + " neither uses an action nor runs"
			}
		}
	}
	return ""
}

// publishCommands says why the run script is not only gh release download and npm publish of a tarball, one command a
// line, or "" when it is.
func publishCommands(script string) string {
	script = strings.ReplaceAll(script, "\\\n", " ")
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.ContainsAny(line, ";&|`") || strings.Contains(line, "$(") {
			return "runs more than one command on a line: " + line
		}
		f := strings.Fields(line)
		switch {
		case len(f) >= 3 && f[0] == "gh" && f[1] == "release" && f[2] == "download":
			for _, arg := range f[3:] {
				if arg == "--archive" || strings.HasPrefix(arg, "--archive=") || arg == "-A" {
					return "downloads the source: " + line
				}
			}
		case len(f) >= 2 && f[0] == "npm" && f[1] == "publish":
			tarball := false
			for _, arg := range f[2:] {
				tarball = tarball || strings.HasSuffix(strings.Trim(arg, `"'`), ".tgz")
			}
			if !tarball {
				return "publishes no .tgz, so npm would pack, and build, on GitHub: " + line
			}
		default:
			return "runs " + line
		}
	}
	return ""
}

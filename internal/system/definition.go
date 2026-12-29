package system

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matta-kelly/crate/internal/member"
	"go.yaml.in/yaml/v3"
)

// An app's definition: its [[apps]] folder, which holds how the app runs in every place. app.yaml is one Pod, the
// same everywhere; dev.yaml is the values (a ConfigMap) and the secrets (a Secret) of a workspace and a check;
// prod.yaml is production's values, whose secrets the node holds. crate plays app.yaml with dev.yaml, rendered for
// its system (render).
const (
	DefinitionFile = "app.yaml"
	DevValuesFile  = "dev.yaml"
	ProdValuesFile = "prod.yaml"
)

// Dev is the change a person's workspace and an attempt make to every container of the definition, so it runs the
// checkout with reload: the dev image, the checkout at its own path as the working folder, its volumes, the user
// the tools member has, and no security context. The app's container (the first) runs its [[apps]] command; an init
// container keeps its own command, which runs from the checkout. Env is added to the app's container, in order.
type Dev struct {
	Image    string
	Checkout string
	Command  string
	Volumes  []DevVolume
	Mounts   []string // host folders at the same path inside, read-only
	Env      []string // KEY=value
}

// DevVolume is a named volume at a path inside each container.
type DevVolume struct {
	Name string
	Path string
}

// Port is one of an app's ports: its name, the label of its route, and its number inside the app.
type Port struct {
	Name string
	Port int
}

// Render is what render makes of a definition for one system.
type Render struct {
	Document  string   // the Pod, then the values and secrets, as one file for kube play
	Pod       string   // the Pod's name: <system>-<app>
	Container string   // the app's container, as podman names it: <pod>-<the first container's name>
	Ports     []Port   // the app's container's ports, by name
	Health    bool     // the app's container has a livenessProbe, which podman runs as its health check
	Secrets   []string // the podman secrets the play makes, one per Secret: <system>.<app>.<its name>
	Files     []string // those of them that the Pod mounts as files: podman makes a volume of the same name for each
	Claims    []string // the volumes of its persistentVolumeClaims, each the system's own: <system>.<claim>
	Values    []string // each value of those Secrets, as the check will hold it: crate masks them in the run's output
}

// readDefinition reads app.yaml and dev.yaml from the app's folder in the checkout.
func readDefinition(checkout, folder string) (definition, values []byte, err error) {
	dir := filepath.Join(checkout, folder)
	if definition, err = os.ReadFile(filepath.Join(dir, DefinitionFile)); err != nil {
		return nil, nil, fmt.Errorf("its folder: %w", err)
	}
	if values, err = os.ReadFile(filepath.Join(dir, DevValuesFile)); err != nil {
		return nil, nil, fmt.Errorf("its folder: %w", err)
	}
	return definition, values, nil
}

// render makes an app's definition and its values one system's: the Pod named <system>-<app>, each Secret named
// <system>.<app>.<its name> (a secret has no label to say whose it is, and a dot is in no system's or app's name) and
// each reference to it with it, so two systems, and two apps of one system, never share a name podman keeps; each image that ends in :VERSION (the one the app ships) made image; and, with dev,
// the workspace's change (Dev). A definition that is not one Pod with a container, and values that are not ConfigMaps
// and Secrets, are refused.
func render(definition, values []byte, system, name, image string, dev *Dev) (Render, error) {
	var pod yaml.Node
	if err := yaml.Unmarshal(definition, &pod); err != nil {
		return Render{}, fmt.Errorf("%s: %w", DefinitionFile, err)
	}
	root := documentRoot(&pod)
	if root == nil || scalar(root, "kind") != "Pod" {
		return Render{}, fmt.Errorf("%s: expected one Pod", DefinitionFile)
	}
	spec := field(root, "spec")
	containers := field(spec, "containers")
	if containers == nil || containers.Kind != yaml.SequenceNode || len(containers.Content) == 0 {
		return Render{}, fmt.Errorf("%s: the Pod has no containers", DefinitionFile)
	}

	out := Render{Pod: system + "-" + name}
	setScalar(ensureMap(root, "metadata"), "name", out.Pod)

	var docs []*yaml.Node
	renamed := map[string]string{}
	for _, doc := range splitDocuments(string(values)) {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
			return Render{}, fmt.Errorf("%s: %w", DevValuesFile, err)
		}
		r := documentRoot(&n)
		if r == nil {
			continue
		}
		switch scalar(r, "kind") {
		case "ConfigMap":
		case "Secret":
			meta := ensureMap(r, "metadata")
			own := scalar(meta, "name")
			renamed[own] = system + "." + name + "." + own
			setScalar(meta, "name", renamed[own])
			out.Secrets = append(out.Secrets, renamed[own])
			out.Values = append(out.Values, secretValues(r)...)
		default:
			return Render{}, fmt.Errorf("%s: a document that is not a ConfigMap or a Secret: %s", DevValuesFile, scalar(r, "kind"))
		}
		docs = append(docs, &n)
	}

	inits := field(spec, "initContainers")
	var all []*yaml.Node
	if inits != nil {
		all = append(all, inits.Content...)
	}
	all = append(all, containers.Content...)
	app := containers.Content[0]
	for _, c := range all {
		if strings.HasSuffix(scalar(c, "image"), ":VERSION") {
			setScalar(c, "image", image)
			// the image is the system's own, made here: never pulled
			setScalar(c, "imagePullPolicy", "IfNotPresent")
		}
		renameSecretRefs(c, renamed)
	}
	if volumes := field(spec, "volumes"); volumes != nil {
		renameSecretRefs(volumes, renamed)
		for _, v := range volumes.Content {
			if name := scalar(field(v, "secret"), "secretName"); slices.Contains(out.Secrets, name) {
				out.Files = append(out.Files, name)
			}
		}
	}
	ownVolumes(spec, system)
	claims, err := ownClaims(spec, system)
	if err != nil {
		return Render{}, err
	}
	out.Claims = claims
	if dev != nil {
		if err := refuseHost(root, spec); err != nil {
			return Render{}, err
		}
		if err := refuseDevices(spec, all); err != nil {
			return Render{}, err
		}
		devVolumes(spec, dev)
		// podman runs the init containers at the first start alone, unless told, and an edit starts the app again
		setField(ensureMap(ensureMap(root, "metadata"), "annotations"), "io.podman.annotations.init.container.type", &yaml.Node{Kind: yaml.ScalarNode, Value: "always"})
		for _, c := range all {
			devContainer(c, dev)
		}
		setSequence(app, "command", []string{"sh", "-c", dev.Command})
		ownEnvFrom(app, docs, dev.Env)
		for _, kv := range dev.Env {
			name, value, _ := strings.Cut(kv, "=")
			setEnv(app, name, value)
		}
	}

	out.Container = out.Pod + "-" + scalar(app, "name")
	out.Health = field(app, "livenessProbe") != nil
	if ports := field(app, "ports"); ports != nil {
		for _, p := range ports.Content {
			var port struct {
				Name          string `yaml:"name"`
				ContainerPort int    `yaml:"containerPort"`
			}
			if err := p.Decode(&port); err != nil {
				return Render{}, fmt.Errorf("%s: a port: %w", DefinitionFile, err)
			}
			if port.Name == "" || port.ContainerPort < 1 || port.ContainerPort > 65535 {
				return Render{}, fmt.Errorf("%s: a port %q %d: expected a name and a containerPort from 1 to 65535", DefinitionFile, port.Name, port.ContainerPort)
			}
			out.Ports = append(out.Ports, Port{Name: port.Name, Port: port.ContainerPort})
		}
	}

	parts := []*yaml.Node{&pod}
	parts = append(parts, docs...)
	var text []string
	for _, n := range parts {
		b, err := yaml.Marshal(n)
		if err != nil {
			return Render{}, err
		}
		text = append(text, string(b))
	}
	out.Document = strings.Join(text, "---\n")
	return out, nil
}

// ownVolumes puts the system's name before that of each emptyDir of a Pod's spec which does not have it, since podman makes a
// volume of just that name, and two workspaces' are not one. It says whether it changed any.
func ownVolumes(spec *yaml.Node, system string) (changed bool) {
	list := func(n *yaml.Node, key string) []*yaml.Node {
		if n = field(n, key); n == nil {
			return nil
		}
		return n.Content
	}
	for _, v := range list(spec, "volumes") {
		name := scalar(v, "name")
		if field(v, "emptyDir") == nil || strings.HasPrefix(name, system+"-") {
			continue
		}
		changed = true
		setScalar(v, "name", system+"-"+name)
		for _, c := range slices.Concat(list(spec, "initContainers"), list(spec, "containers")) {
			for _, m := range list(c, "volumeMounts") {
				if scalar(m, "name") == name {
					setScalar(m, "name", system+"-"+name)
				}
			}
		}
	}
	return changed
}

// ownClaims names the volume of each persistentVolumeClaim of a Pod's spec <system>.<claim>, and gives those names, each
// once. podman would make a volume of the claim's name alone, which every workspace of the repo and every check would share:
// so each is the system's own, made with its labels before its apps (plan), and gone at its end. A claim with a dot is
// refused, as <system>.<claim> could then be a secret volume's name (<system>.<app>.<its name>). Production plays the
// definition as it is, so there the claim is the node's own volume.
func ownClaims(spec *yaml.Node, system string) (claims []string, err error) {
	volumes := field(spec, "volumes")
	if volumes == nil {
		return nil, nil
	}
	for _, v := range volumes.Content {
		claim := field(v, "persistentVolumeClaim")
		if claim == nil {
			continue
		}
		name := scalar(claim, "claimName")
		if strings.Contains(name, ".") {
			return nil, fmt.Errorf("%s: the claim %s has a dot: a workspace names its volume <workspace>.<claim>, so a claim with no dot never meets a secret volume's name", DefinitionFile, name)
		}
		setScalar(claim, "claimName", system+"."+name)
		if !slices.Contains(claims, system+"."+name) {
			claims = append(claims, system+"."+name)
		}
	}
	return claims, nil
}

// allowedAnnotations are the annotations a definition's Pod may carry in a workspace: those the repos' definitions use.
// io.containers.sdnotify only says when systemd calls the unit ready. Any other is refused, whichever its name: a
// podman annotation sets a container's seccomp profile, privileged mode, user namespace or ulimits, and a Kubernetes
// seccomp one (seccomp.security.alpha.kubernetes.io/pod, container.seccomp.security.alpha.kubernetes.io/<name>) sets its
// profile too.
var allowedAnnotations = map[string]bool{"io.containers.sdnotify": true}

// refuseHost refuses what a definition says of the Pod that would let the change's code, run in the dev image, reach
// further than the confinement of devContainer gives it: the host's network, process ids, IPC or users, a process
// namespace shared between containers, the Pod's own securityContext (its sysctls, its seccomp profile, its user), a
// hostPath volume (the account's podman socket or home would be a way past every flag; crate adds its own, the checkout
// and the mounts, after this), a hostPort on a container, and any annotation but the allowed ones. A definition in a
// check is the one production runs, and is not refused.
func refuseHost(root, spec *yaml.Node) error {
	for _, key := range []string{"hostNetwork", "hostPID", "hostIPC", "shareProcessNamespace"} {
		if f := field(spec, key); f != nil && f.Value != "false" {
			return fmt.Errorf("%s: a workspace refuses %s: the dev server runs the change's code, and the host is not its own", DefinitionFile, key)
		}
	}
	for _, key := range []string{"hostUsers", "securityContext"} {
		if field(spec, key) != nil {
			return fmt.Errorf("%s: a workspace refuses the Pod's %s: the dev server runs the change's code, confined as the tools member is", DefinitionFile, key)
		}
	}
	if volumes := field(spec, "volumes"); volumes != nil {
		for _, v := range volumes.Content {
			if field(v, "hostPath") != nil {
				return fmt.Errorf("%s: a workspace refuses the hostPath volume %s: the dev server runs the change's code, and the host's folders are not its own", DefinitionFile, scalar(v, "name"))
			}
		}
	}
	for _, list := range []string{"initContainers", "containers"} {
		containers := field(spec, list)
		if containers == nil {
			continue
		}
		for _, c := range containers.Content {
			ports := field(c, "ports")
			if ports == nil {
				continue
			}
			for _, p := range ports.Content {
				if hp := field(p, "hostPort"); hp != nil && hp.Value != "" && hp.Value != "0" {
					return fmt.Errorf("%s: a workspace refuses a hostPort (%s of %s): the dev server is reached through crate's router", DefinitionFile, hp.Value, scalar(c, "name"))
				}
			}
		}
	}
	if annotations := field(field(root, "metadata"), "annotations"); annotations != nil {
		for i := 0; i+1 < len(annotations.Content); i += 2 {
			if key := annotations.Content[i].Value; !allowedAnnotations[key] {
				return fmt.Errorf("%s: a workspace refuses the annotation %s: only %s is allowed, and any other could change what the dev server may do", DefinitionFile, key, "io.containers.sdnotify")
			}
		}
	}
	return nil
}

// refuseDevices refuses an imagePullSecrets, which names a secret of the account's own store, and a resources key but cpu
// and memory: podman 5.4.2's kube play reads the keys of resources.limits as device names (a CDI device,
// "vendor.com/class=name", is set up for the container, and one it cannot resolve fails the start: tried), so a definition
// could pass a device through. A definition in a check is the one production runs.
func refuseDevices(spec *yaml.Node, containers []*yaml.Node) error {
	if field(spec, "imagePullSecrets") != nil {
		return fmt.Errorf("%s: a workspace refuses imagePullSecrets: it names a secret of the account's own store", DefinitionFile)
	}
	for _, c := range containers {
		resources := field(c, "resources")
		for _, kind := range []string{"limits", "requests"} {
			m := field(resources, kind)
			if m == nil {
				continue
			}
			for i := 0; i+1 < len(m.Content); i += 2 {
				if key := m.Content[i].Value; key != "cpu" && key != "memory" {
					return fmt.Errorf("%s: a workspace refuses the resource %s of %s: podman reads such a key as a device, and only cpu and memory are allowed", DefinitionFile, key, scalar(c, "name"))
				}
			}
		}
	}
	return nil
}

// devVolumes adds the workspace's volumes to the Pod: the checkout, each caller's mount, and each named volume.
func devVolumes(spec *yaml.Node, dev *Dev) {
	volumes := ensureSeq(spec, "volumes")
	add := func(name string, source map[string]any) {
		var n yaml.Node
		_ = n.Encode(map[string]any{"name": name})
		for key, value := range source {
			var v yaml.Node
			_ = v.Encode(value)
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, &v)
		}
		volumes.Content = append(volumes.Content, &n)
	}
	add("crate-checkout", map[string]any{"hostPath": map[string]string{"path": dev.Checkout, "type": "Directory"}})
	for i, mount := range dev.Mounts {
		add(fmt.Sprintf("crate-mount-%d", i), map[string]any{"hostPath": map[string]string{"path": mount, "type": "Directory"}})
	}
	for _, v := range dev.Volumes {
		add(v.Name, map[string]any{"persistentVolumeClaim": map[string]string{"claimName": v.Name}})
	}
}

// devContainer makes one container run the checkout: the dev image, the checkout as its working folder, its mounts,
// the tools member's user (container root) and HOME, and a security context of crate's own that replaces the definition's:
// every capability dropped but member.Caps, and no privilege escalation. The definition's own (a read-only root, its
// user) is the built image's, and the dev server writes into the checkout.
func devContainer(c *yaml.Node, dev *Dev) {
	setScalar(c, "image", dev.Image)
	setScalar(c, "imagePullPolicy", "IfNotPresent")
	setScalar(c, "workingDir", dev.Checkout)
	deleteField(c, "securityContext")
	var sc yaml.Node
	caps := map[string]any{"drop": []string{"ALL"}}
	if len(member.Caps) > 0 {
		caps["add"] = member.Caps
	}
	_ = sc.Encode(map[string]any{"runAsUser": 0, "runAsGroup": 0, "allowPrivilegeEscalation": false, "capabilities": caps})
	setField(c, "securityContext", &sc)
	mounts := ensureSeq(c, "volumeMounts")
	add := func(name, path string, readOnly bool) {
		var n yaml.Node
		m := map[string]any{"name": name, "mountPath": path}
		if readOnly {
			m["readOnly"] = true
		}
		_ = n.Encode(m)
		mounts.Content = append(mounts.Content, &n)
	}
	add("crate-checkout", dev.Checkout, false)
	for i, mount := range dev.Mounts {
		add(fmt.Sprintf("crate-mount-%d", i), mount, true)
	}
	for _, v := range dev.Volumes {
		add(v.Name, v.Path, false)
	}
	setEnv(c, "HOME", "/home/node")
}

// renameSecretRefs points each secretKeyRef and secretRef of a container at its Secret's new name.
func renameSecretRefs(n *yaml.Node, renamed map[string]string) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, value := n.Content[i].Value, n.Content[i+1]
			if (key == "secretKeyRef" || key == "secretRef") && value.Kind == yaml.MappingNode {
				if to, ok := renamed[scalar(value, "name")]; ok {
					setScalar(value, "name", to)
				}
			}
			// a volume of the Secret's keys as files
			if key == "secret" && value.Kind == yaml.MappingNode {
				if to, ok := renamed[scalar(value, "secretName")]; ok {
					setScalar(value, "secretName", to)
				}
			}
		}
	}
	for _, child := range n.Content {
		renameSecretRefs(child, renamed)
	}
}

// ownEnvFrom makes way for the env (KEY=value) that a workspace gives a container whose envFrom has one of those names:
// podman 5.4.2's kube play lets envFrom win over env, where Kubernetes lets env win. So each key of its envFrom becomes an
// env entry that names the key, in order and over the container's own, as podman has it, and what is set next wins. A
// source that is not in docs (the values and secrets of dev.yaml, renamed) stays as it is, and so does a container with no
// such name.
func ownEnvFrom(c *yaml.Node, docs []*yaml.Node, env []string) {
	from := field(c, "envFrom")
	if from == nil {
		return
	}
	type key struct{ ref, source, name string }
	var keys []key
	var others []*yaml.Node
	for _, entry := range from.Content {
		found := false
		for _, kind := range []struct{ source, doc, ref string }{{"configMapRef", "ConfigMap", "configMapKeyRef"}, {"secretRef", "Secret", "secretKeyRef"}} {
			source := scalar(field(entry, kind.source), "name")
			for _, doc := range docs {
				r := documentRoot(doc)
				if source == "" || scalar(r, "kind") != kind.doc || scalar(field(r, "metadata"), "name") != source {
					continue
				}
				found = true
				for _, part := range []string{"data", "stringData"} {
					if m := field(r, part); m != nil {
						for i := 0; i+1 < len(m.Content); i += 2 {
							keys = append(keys, key{kind.ref, source, m.Content[i].Value})
						}
					}
				}
			}
		}
		if !found {
			others = append(others, entry)
		}
	}
	if !slices.ContainsFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(keys, func(k key) bool { return k.name == name })
	}) {
		return
	}
	for _, k := range keys {
		putEnv(c, k.name, map[string]any{"name": k.name, "valueFrom": map[string]any{k.ref: map[string]string{"name": k.source, "key": k.name}}})
	}
	if from.Content = others; len(others) == 0 {
		deleteField(c, "envFrom")
	}
}

// setEnv sets one env entry of a container by name, in place when it is there, else at the end.
func setEnv(c *yaml.Node, name, value string) {
	putEnv(c, name, map[string]any{"name": name, "value": value})
}

func putEnv(c *yaml.Node, name string, as map[string]any) {
	env := ensureSeq(c, "env")
	var entry yaml.Node
	_ = entry.Encode(as)
	for i, e := range env.Content {
		if scalar(e, "name") == name {
			env.Content[i] = &entry
			return
		}
	}
	env.Content = append(env.Content, &entry)
}

func documentRoot(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.DocumentNode && len(n.Content) == 1 && n.Content[0].Kind == yaml.MappingNode {
		return n.Content[0]
	}
	return nil
}

func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node, key string) string {
	if v := field(n, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

func setField(n *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1] = value
			return
		}
	}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, value)
}

func deleteField(n *yaml.Node, key string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}

func setScalar(n *yaml.Node, key, value string) {
	setField(n, key, &yaml.Node{Kind: yaml.ScalarNode, Value: value})
}

func setSequence(n *yaml.Node, key string, values []string) {
	var v yaml.Node
	_ = v.Encode(values)
	setField(n, key, &v)
}

// ensureMap and ensureSeq are a field of n of that kind, made when absent. Each yaml.Node a caller passes in is a
// mapping, so the field can be added.
func ensureMap(n *yaml.Node, key string) *yaml.Node {
	if v := field(n, key); v != nil && v.Kind == yaml.MappingNode {
		return v
	}
	v := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setField(n, key, v)
	return v
}

func ensureSeq(n *yaml.Node, key string) *yaml.Node {
	if v := field(n, key); v != nil && v.Kind == yaml.SequenceNode {
		v.Style = 0
		return v
	}
	v := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	setField(n, key, v)
	return v
}

// secretValues are the values of a Secret document: each of stringData as it is, and each of data as it is and
// decoded (base64, as Kubernetes keeps it).
func secretValues(secret *yaml.Node) []string {
	var values []string
	if m := field(secret, "stringData"); m != nil && m.Kind == yaml.MappingNode {
		for i := 1; i < len(m.Content); i += 2 {
			values = append(values, m.Content[i].Value)
		}
	}
	if m := field(secret, "data"); m != nil && m.Kind == yaml.MappingNode {
		for i := 1; i < len(m.Content); i += 2 {
			values = append(values, m.Content[i].Value)
			if dec, err := base64.StdEncoding.DecodeString(m.Content[i].Value); err == nil {
				values = append(values, string(dec))
			}
		}
	}
	return values
}

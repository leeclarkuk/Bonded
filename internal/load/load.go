// Package load reads manifests: Bonded's own DataBoundaries, strictly,
// and every other object as it is, for the sources to read.
package load

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Bonded/api/v1alpha1"
	"github.com/leeclarkuk/Bonded/internal/flow"
	"github.com/leeclarkuk/Bonded/internal/region"
	"github.com/leeclarkuk/Bonded/internal/terraform"
)

// Object is any manifest that is not a DataBoundary.
type Object struct {
	APIVersion string
	Kind       string
	Namespace  string // as written; empty for cluster-scoped objects and for namespaced ones that left it out
	Name       string
	Origin     string // the file it came from
	Raw        map[string]any
}

// Group is the API group, "" for the core group.
func (o Object) Group() string {
	g, _, ok := strings.Cut(o.APIVersion, "/")
	if !ok {
		return ""
	}
	return g
}

// Input is everything read from the manifests.
type Input struct {
	Boundaries []v1alpha1.DataBoundary
	Objects    []Object
	// DefaultNamespace is for namespaced objects that have none.
	DefaultNamespace string
	// Namespaces seen anywhere: Namespace objects, metadata, and scopes.
	Namespaces map[string]bool
	// Terraform is the Terraform configuration, one module per directory.
	Terraform []*terraform.Module
	Warnings  []string
}

// Files reads manifests from files and directories.
func Files(paths []string, defaultNamespace string) (*Input, error) {
	if len(paths) == 0 {
		return nil, errors.New("no input paths given")
	}
	if defaultNamespace == "" {
		defaultNamespace = "default"
	}
	in := &Input{DefaultNamespace: defaultNamespace, Namespaces: map[string]bool{}}
	files, err := expand(paths)
	if err != nil {
		return nil, err
	}
	var tf []string
	for _, f := range files {
		if ext := filepath.Ext(f); ext == ".tf" || ext == ".tfvars" {
			tf = append(tf, f)
			continue
		}
		if err := in.addFile(f); err != nil {
			return nil, err
		}
	}
	if in.Terraform, err = terraform.Load(tf); err != nil {
		return nil, err
	}
	for _, b := range in.Boundaries {
		for _, ns := range b.Spec.Scope.Namespaces {
			in.Namespaces[ns] = true
		}
	}
	sort.SliceStable(in.Boundaries, func(i, j int) bool {
		return Key(in.Boundaries[i].Metadata) < Key(in.Boundaries[j].Metadata)
	})
	return in, nil
}

// Key is namespace/name.
func Key(m v1alpha1.ObjectMeta) string { return m.Namespace + "/" + m.Name }

// ByKind returns the objects of one group and kind.
func (in *Input) ByKind(group, kind string) []Object {
	var out []Object
	for _, o := range in.Objects {
		if o.Kind == kind && o.Group() == group {
			out = append(out, o)
		}
	}
	return out
}

func expand(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if p == "-" {
			return nil, errors.New("stdin is not supported yet")
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == ".terraform" {
					return filepath.SkipDir // providers and modules Terraform downloaded
				}
				return nil
			}
			name := strings.ToLower(d.Name())
			if strings.HasSuffix(name, ".tf.json") || strings.HasSuffix(name, ".tfvars.json") {
				return nil // Terraform's JSON syntax isn't read
			}
			switch filepath.Ext(name) {
			case ".yaml", ".yml", ".json", ".tf", ".tfvars":
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (in *Input) addFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for i := 0; ; i++ {
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("%s: document %d: %w", path, i+1, err)
		}
		if err := in.addObject(obj, path); err != nil {
			return err
		}
	}
}

func (in *Input) addObject(obj map[string]any, origin string) error {
	if obj == nil {
		return nil
	}
	kind, _ := obj["kind"].(string)
	if items, ok := obj["items"].([]any); ok && strings.HasSuffix(kind, "List") {
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				if err := in.addObject(m, origin); err != nil {
					return err
				}
			}
		}
		return nil
	}
	apiVersion, _ := obj["apiVersion"].(string)
	md, _ := obj["metadata"].(map[string]any)
	name, _ := md["name"].(string)
	ns, _ := md["namespace"].(string)
	if apiVersion == "" || kind == "" {
		in.Warnings = append(in.Warnings, fmt.Sprintf("%s: skipped a document with no apiVersion or kind", origin))
		return nil
	}
	if ns != "" {
		in.Namespaces[ns] = true
	}
	if apiVersion == "v1" && kind == "Namespace" {
		in.Namespaces[name] = true
	}
	if apiVersion != v1alpha1.APIVersion {
		in.Objects = append(in.Objects, Object{APIVersion: apiVersion, Kind: kind, Namespace: ns, Name: name, Origin: origin, Raw: obj})
		return nil
	}
	if kind != v1alpha1.KindDataBoundary {
		in.Warnings = append(in.Warnings, fmt.Sprintf("%s: unknown kind %s in %s", origin, kind, v1alpha1.APIVersion))
		return nil
	}
	raw, err := yaml.Marshal(obj)
	if err != nil {
		return err
	}
	var b v1alpha1.DataBoundary
	if err := yaml.UnmarshalStrict(raw, &b); err != nil {
		return fmt.Errorf("%s: DataBoundary: %w", origin, err)
	}
	if b.Metadata.Namespace == "" {
		b.Metadata.Namespace = in.DefaultNamespace
	}
	if len(b.Spec.Scope.Namespaces) == 0 {
		b.Spec.Scope.Namespaces = []string{b.Metadata.Namespace}
	}
	if err := Validate(b); err != nil {
		return fmt.Errorf("%s: DataBoundary %s: %w", origin, Key(b.Metadata), err)
	}
	in.Boundaries = append(in.Boundaries, b)
	return nil
}

// Validate checks the fields Bonded parses: regions, the cluster's
// region, endpoints and exceptions.
func Validate(b v1alpha1.DataBoundary) error {
	if b.Metadata.Name == "" {
		return errors.New("metadata.name is empty")
	}
	if _, err := region.NewBoundary(b.Spec.Regions); err != nil {
		return fmt.Errorf("spec.regions: %w", err)
	}
	if l, err := region.Parse(b.Spec.Cluster.Region); err != nil || l.Region == "" {
		if err == nil {
			err = fmt.Errorf("%q is a country; the cluster needs a cloud region", b.Spec.Cluster.Region)
		}
		return fmt.Errorf("spec.cluster.region: %w", err)
	}
	for i, e := range b.Spec.Endpoints {
		if e.Host == "" {
			return fmt.Errorf("spec.endpoints[%d].host is empty", i)
		}
		if _, err := region.Parse(e.Region); err != nil {
			return fmt.Errorf("spec.endpoints[%d].region: %w", i, err)
		}
	}
	for i, x := range b.Spec.Exceptions {
		if x.To == "" {
			return fmt.Errorf("spec.exceptions[%d].to is empty", i)
		}
		if x.Reason == "" {
			return fmt.Errorf("spec.exceptions[%d].reason is empty: an exception needs one on record", i)
		}
		if _, err := flow.ParseData(x.Data); err != nil {
			return fmt.Errorf("spec.exceptions[%d].data: %w", i, err)
		}
	}
	return nil
}

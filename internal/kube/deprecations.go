package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/metadata"
	"sigs.k8s.io/yaml"
)

// What breaks when the cluster is upgraded: which deprecated or removed APIs
// the cluster, its Helm releases and its clients still use. The table of APIs
// is in deprecations_table.go.

// MinorVersion is a Kubernetes release such as 1.31.
type MinorVersion struct{ Major, Minor int }

func (v MinorVersion) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// IsZero tells that the release is not known.
func (v MinorVersion) IsZero() bool { return v == MinorVersion{} }

// Compare is -1, 0 or 1 as v is before, equal to or after o.
func (v MinorVersion) Compare(o MinorVersion) int {
	if v.Major != o.Major {
		return cmpInt(v.Major, o.Major)
	}
	return cmpInt(v.Minor, o.Minor)
}

// Next is the next minor release.
func (v MinorVersion) Next() MinorVersion { return MinorVersion{v.Major, v.Minor + 1} }

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

var versionRe = regexp.MustCompile(`^v?(\d+)\.(\d+)`)

// ParseMinorVersion reads "1.31", "v1.31.4", "v1.31.4-gke.100" or
// "v1.31.4+k3s1".
func ParseMinorVersion(s string) (MinorVersion, bool) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return MinorVersion{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	if maj == 0 { // a development build says v0.0.0
		return MinorVersion{}, false
	}
	return MinorVersion{maj, min}, true
}

// ServerMinor is the release of an API server: its git version, or else its
// major and minor fields, which providers write as "1" and "31+".
func ServerMinor(gitVersion, major, minor string) (MinorVersion, bool) {
	if v, ok := ParseMinorVersion(gitVersion); ok {
		return v, true
	}
	return ParseMinorVersion(strings.TrimSpace(major) + "." + strings.TrimRight(strings.TrimSpace(minor), "+- "))
}

// APIDeprecation is one version of a kind that was deprecated and then
// removed.
type APIDeprecation struct {
	Group, Version, Kind string
	Deprecated, Removed  MinorVersion // Removed is zero: deprecated, no removal date
	Replacement          string       // apiVersion to use instead
	Note                 string
}

// APIVersion is "group/version".
func (d APIDeprecation) APIVersion() string {
	if d.Group == "" {
		return d.Version
	}
	return d.Group + "/" + d.Version
}

// ReplacementText says what to use instead.
func (d APIDeprecation) ReplacementText() string {
	switch {
	case d.Replacement != "":
		return d.Replacement
	case d.Note != "":
		return d.Note
	}
	return "replacement not known" // the metric names APIs the table does not know
}

// DeprecationBucket says how urgent a deprecated API is for a cluster.
type DeprecationBucket int

const (
	BucketRemoved        DeprecationBucket = iota // not served by this cluster any more
	BucketNext                                    // removed in the next minor release
	BucketLater                                   // removed in a later release
	BucketDeprecatedOnly                          // deprecated, no removal date
)

// Bucket classifies d for a cluster at release cur; without cur (not known)
// a removal counts as a later one.
func (d APIDeprecation) Bucket(cur MinorVersion, known bool) DeprecationBucket {
	switch {
	case d.Removed.IsZero():
		return BucketDeprecatedOnly
	case !known:
		return BucketLater
	case d.Removed.Compare(cur) <= 0:
		return BucketRemoved
	case d.Removed.Compare(cur.Next()) == 0:
		return BucketNext
	}
	return BucketLater
}

var (
	apiDeprecations []APIDeprecation
	depIndex        map[[3]string]int // group, version, kind -> index
	depTargets      map[[2]string]bool
)

func init() {
	mustMinor := func(s string) MinorVersion {
		if s == "" {
			return MinorVersion{}
		}
		v, ok := ParseMinorVersion(s)
		if !ok {
			panic("deprecation table: bad release " + s)
		}
		return v
	}
	depIndex = map[[3]string]int{}
	depTargets = map[[2]string]bool{}
	for i, r := range depRows {
		apiDeprecations = append(apiDeprecations, APIDeprecation{Group: r.group, Version: r.version, Kind: r.kind,
			Deprecated: mustMinor(r.deprecated), Removed: mustMinor(r.removed), Replacement: r.replacement, Note: r.note})
		depIndex[[3]string{r.group, r.version, r.kind}] = i
		if r.replacement != "" {
			// The objects live on under the replacement, which is what the cluster lists.
			if gv, err := schema.ParseGroupVersion(r.replacement); err == nil {
				depTargets[[2]string{gv.Group, r.kind}] = true
			}
		}
	}
}

// LookupDeprecation finds the deprecated API an apiVersion and kind belong to.
func LookupDeprecation(apiVersion, kind string) (APIDeprecation, bool) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return APIDeprecation{}, false
	}
	i, ok := depIndex[[3]string{gv.Group, gv.Version, kind}]
	if !ok {
		return APIDeprecation{}, false
	}
	return apiDeprecations[i], true
}

// Where a finding was seen.
const (
	DepFromHelm   = "helm"   // the manifest of a Helm release
	DepFromObject = "object" // what the last client wrote on an object
	DepFromMetric = "metric" // the API server says someone requested it
)

// DeprecationFinding is one use of a deprecated API. It never holds
// manifest contents.
type DeprecationFinding struct {
	Source string
	API    APIDeprecation

	// Kind, Namespace and Name are the object (Name is empty for a metric).
	Kind, Namespace, Name string
	// Release and ReleaseNamespace: the Helm release (DepFromHelm).
	Release, ReleaseNamespace string
	// Resource: what to open for the object, if the cluster serves it.
	Resource Resource
	// LastApplied: the kubectl.kubernetes.io/last-applied-configuration annotation
	// names the old version; Managers: the field managers whose last write used it.
	LastApplied bool
	Managers    []string
	// Resource name and subresource requested, for a metric.
	Requested string
}

// SourceStatus says what a source of findings did.
type SourceStatus struct {
	Name    string
	Checked string // what was read
	Problem string // why it was not read, or not all of it
}

// DeprecationReport is the result of Deprecations.
type DeprecationReport struct {
	GitVersion   string
	Version      MinorVersion
	VersionKnown bool
	Findings     []DeprecationFinding
	Sources      []SourceStatus
}

// Bounds of the work, so that a large cluster does not take minutes.
var (
	depMaxReleases = 500 // Helm releases read
	depPageSize    = int64(500)
	depMaxPages    = 10           // pages of objects per kind
	depMaxObjects  = int64(50000) // objects in all
	depBudget      = 35 * time.Second
)

// Kinds written by controllers, many and never by a person: not worth reading.
var depSkipKinds = map[string]bool{"Event": true, "EndpointSlice": true, "Lease": true, "ReplicaSet": true,
	"ControllerRevision": true, "CSIStorageCapacity": true}

// depEnv is what the check reads; tests replace it.
type depEnv struct {
	version  func() (*version.Info, error)
	releases func(ctx context.Context) ([]HelmReleaseRef, error)
	manifest func(ctx context.Context, ref HelmReleaseRef) (string, error)
	list     func(ctx context.Context, r Resource, cont string, limit int64) (*metav1.PartialObjectMetadataList, error)
	metrics  func(ctx context.Context) ([]byte, error)
}

func (c *Client) depEnv() depEnv {
	var once sync.Once
	var mc metadata.Interface
	var mcErr error
	return depEnv{
		version:  func() (*version.Info, error) { return c.Core.Discovery().ServerVersion() },
		releases: func(ctx context.Context) ([]HelmReleaseRef, error) { return c.HelmReleases(ctx, "") },
		manifest: func(ctx context.Context, ref HelmReleaseRef) (string, error) {
			s, err := c.Core.CoreV1().Secrets(ref.Namespace).Get(ctx, ref.Secret, metav1.GetOptions{})
			if err != nil {
				return "", err
			}
			r, err := DecodeHelmRelease(s.Data["release"])
			if err != nil {
				return "", err
			}
			return r.Manifest, nil
		},
		list: func(ctx context.Context, r Resource, cont string, limit int64) (*metav1.PartialObjectMetadataList, error) {
			once.Do(func() { mc, mcErr = metadata.NewForConfig(c.Config) })
			if mcErr != nil {
				return nil, mcErr
			}
			// Metadata only: the annotations and managed fields are in it, the spec is not.
			return mc.Resource(r.GVR()).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{Limit: limit, Continue: cont})
		},
		metrics: func(ctx context.Context) ([]byte, error) {
			return c.Core.Discovery().RESTClient().Get().AbsPath("/metrics").DoRaw(ctx)
		},
	}
}

// Deprecations finds what the cluster, its Helm releases and its clients use
// of deprecated APIs. Each source can be refused or fail on its own: the
// report says which ones could not be read. It stops reading after a while
// and says so.
func (c *Client) Deprecations(ctx context.Context, cat *Catalog) *DeprecationReport {
	ctx, cancel := context.WithTimeout(ctx, depBudget)
	defer cancel()
	return checkDeprecations(ctx, c.depEnv(), cat)
}

func checkDeprecations(ctx context.Context, env depEnv, cat *Catalog) *DeprecationReport {
	rep := &DeprecationReport{}
	if vi, err := env.version(); err == nil && vi != nil {
		rep.GitVersion = vi.GitVersion
		rep.Version, rep.VersionKnown = ServerMinor(vi.GitVersion, vi.Major, vi.Minor)
	}
	var (
		wg                sync.WaitGroup
		helmF, objF, metF []DeprecationFinding
		helmS, objS, metS SourceStatus
	)
	wg.Add(3)
	go func() { defer wg.Done(); helmF, helmS = checkHelmManifests(ctx, env, cat) }()
	go func() { defer wg.Done(); objF, objS = checkObjectVersions(ctx, env, cat) }()
	go func() { defer wg.Done(); metF, metS = checkDeprecatedMetric(ctx, env) }()
	wg.Wait()
	rep.Findings = slices.Concat(helmF, objF, metF)
	rep.Sources = []SourceStatus{helmS, objS, metS}
	sortDeprecationFindings(rep.Findings)
	return rep
}

func sortDeprecationFindings(fs []DeprecationFinding) {
	order := map[string]int{DepFromHelm: 0, DepFromObject: 1, DepFromMetric: 2}
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if c := a.API.Removed.Compare(b.API.Removed); c != 0 {
			return c < 0
		}
		ka := []string{a.API.Group, a.API.Kind, a.ReleaseNamespace, a.Release, a.Namespace, a.Name, a.API.Version}
		kb := []string{b.API.Group, b.API.Kind, b.ReleaseNamespace, b.Release, b.Namespace, b.Name, b.API.Version}
		if c := slices.Compare(ka, kb); c != 0 {
			return c < 0
		}
		return order[a.Source] < order[b.Source]
	})
}

// problemText says why a read failed, in a few words.
func problemText(err error) string {
	switch {
	case apierrors.IsForbidden(err):
		return "not allowed (RBAC)"
	case errors.Is(err, context.DeadlineExceeded):
		return "stopped, time ran out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return FirstLine(err.Error())
}

func depCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// ---- Helm releases ---------------------------------------------------------------

// ManifestDoc is what is kept of a document of a Helm manifest: never its
// contents, which may hold secrets.
type ManifestDoc struct{ APIVersion, Kind, Name, Namespace string }

// manifestObject is the part of a document that is read.
type manifestObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Items []manifestObject `json:"items"` // of a List
}

// docs adds the object, or those of a List, to out.
func (o manifestObject) docs(out []ManifestDoc) []ManifestDoc {
	if strings.HasSuffix(o.Kind, "List") && len(o.Items) > 0 {
		for _, i := range o.Items {
			out = i.docs(out)
		}
		return out
	}
	if o.APIVersion == "" || o.Kind == "" {
		return out
	}
	return append(out, ManifestDoc{o.APIVersion, o.Kind, o.Metadata.Name, o.Metadata.Namespace})
}

// ManifestDocs lists the objects of a manifest that have an apiVersion and a
// kind, also those inside a List; unread counts the documents that are not
// valid.
func ManifestDocs(manifest string) (out []ManifestDoc, unread int) {
	for _, part := range strings.Split("\n"+manifest, "\n---") {
		if !strings.Contains(part, "apiVersion") {
			continue
		}
		var o manifestObject
		if yaml.Unmarshal([]byte(part), &o) != nil {
			// items is not always a list of objects: a CRD may use the name
			var one struct {
				manifestObject
				Items any `json:"items"`
			}
			if yaml.Unmarshal([]byte(part), &one) != nil {
				unread++
				continue
			}
			o = one.manifestObject
			o.Items = nil
		}
		out = o.docs(out)
	}
	return out, unread
}

func checkHelmManifests(ctx context.Context, env depEnv, cat *Catalog) ([]DeprecationFinding, SourceStatus) {
	st := SourceStatus{Name: "Helm releases"}
	all, err := env.releases(ctx)
	if err != nil {
		st.Problem = problemText(err)
		return nil, st
	}
	var refs []HelmReleaseRef
	for _, r := range all {
		if r.Status != "uninstalled" && r.Status != "uninstalling" {
			refs = append(refs, r)
		}
	}
	if len(refs) > depMaxReleases {
		st.Problem = fmt.Sprintf("only the first %d of %d releases were read", depMaxReleases, len(refs))
		refs = refs[:depMaxReleases]
	}
	var (
		mu         sync.Mutex
		out        []DeprecationFinding
		failed     int
		unread     int // documents
		firstError error
		wg         sync.WaitGroup
		sem        = make(chan struct{}, 6)
	)
	for _, ref := range refs {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			manifest, err := env.manifest(ctx, ref)
			var fs []DeprecationFinding
			bad := 0
			if err == nil {
				fs, bad = helmFindings(ref, manifest, cat)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				if firstError == nil {
					firstError = err
				}
				return
			}
			out = append(out, fs...)
			unread += bad
		}()
	}
	wg.Wait()
	st.Checked = depCount(len(refs)-failed, "release", "releases") + " (latest revision)"
	problem := func(p string) {
		if st.Problem != "" {
			p = st.Problem + "; " + p
		}
		st.Problem = p
	}
	if failed > 0 {
		problem(fmt.Sprintf("%s could not be read: %s", depCount(failed, "release", "releases"), problemText(firstError)))
	}
	if unread > 0 {
		problem(depCount(unread, "document", "documents") + " of their manifests could not be read")
	}
	return out, st
}

// helmFindings: the deprecated APIs in the manifest of one release, and how
// many of its documents could not be read.
func helmFindings(ref HelmReleaseRef, manifest string, cat *Catalog) (out []DeprecationFinding, unread int) {
	seen := map[string]bool{}
	docs, unread := ManifestDocs(manifest)
	for _, d := range docs {
		api, ok := LookupDeprecation(d.APIVersion, d.Kind)
		if !ok {
			continue
		}
		ns := d.Namespace
		if ns == "" {
			ns = ref.Namespace
			if r, ok := currentResource(cat, api); ok && !r.Namespaced {
				ns = ""
			}
		}
		key := d.APIVersion + "|" + d.Kind + "|" + ns + "|" + d.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		f := DeprecationFinding{Source: DepFromHelm, API: api, Kind: d.Kind, Namespace: ns, Name: d.Name,
			Release: ref.Name, ReleaseNamespace: ref.Namespace}
		f.Resource, _ = currentResource(cat, api)
		out = append(out, f)
	}
	return out, unread
}

// currentResource is what the cluster serves in place of a deprecated API.
func currentResource(cat *Catalog, api APIDeprecation) (Resource, bool) {
	if cat == nil || api.Replacement == "" {
		return Resource{}, false
	}
	gv, err := schema.ParseGroupVersion(api.Replacement)
	if err != nil {
		return Resource{}, false
	}
	for _, r := range cat.All {
		if r.Group == gv.Group && r.Kind == api.Kind {
			return r, true
		}
	}
	return Resource{}, false
}

// ---- Objects ---------------------------------------------------------------------

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// objectUses finds the deprecated API versions a client wrote an object with.
// Only the apiVersion of the annotation is read, never the rest of it.
func objectUses(r Resource, pm metav1.PartialObjectMetadata) []DeprecationFinding {
	byVersion := map[string]*DeprecationFinding{}
	add := func(apiVersion string) *DeprecationFinding {
		api, ok := LookupDeprecation(apiVersion, r.Kind)
		if !ok {
			return nil
		}
		f := byVersion[apiVersion]
		if f == nil {
			f = &DeprecationFinding{Source: DepFromObject, API: api, Kind: r.Kind, Namespace: pm.Namespace, Name: pm.Name, Resource: r}
			byVersion[apiVersion] = f
		}
		return f
	}
	if a := pm.Annotations[lastAppliedAnnotation]; a != "" {
		var o struct {
			APIVersion string `json:"apiVersion"`
		}
		if json.Unmarshal([]byte(a), &o) == nil && o.APIVersion != "" {
			if f := add(o.APIVersion); f != nil {
				f.LastApplied = true
			}
		}
	}
	for _, mf := range pm.ManagedFields {
		if f := add(mf.APIVersion); f != nil && mf.Manager != "" && !slices.Contains(f.Managers, mf.Manager) {
			f.Managers = append(f.Managers, mf.Manager)
		}
	}
	var out []DeprecationFinding
	for _, f := range byVersion {
		sort.Strings(f.Managers)
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].API.Version < out[j].API.Version })
	return out
}

func checkObjectVersions(ctx context.Context, env depEnv, cat *Catalog) ([]DeprecationFinding, SourceStatus) {
	st := SourceStatus{Name: "Objects (last applied and managed fields)"}
	if cat == nil {
		st.Problem = "the API list of the cluster is not known"
		return nil, st
	}
	var targets []Resource
	for _, r := range cat.All {
		if depTargets[[2]string{r.Group, r.Kind}] && !depSkipKinds[r.Kind] && r.Can("list") {
			targets = append(targets, r)
		}
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].ID() < targets[j].ID() })
	if len(targets) == 0 {
		st.Checked = "no kind to look at"
		return nil, st
	}
	var (
		mu       sync.Mutex
		out      []DeprecationFinding
		objects  int
		readKind int
		problems = map[string][]string{} // reason -> kinds
		budget   atomic.Int64
		wg       sync.WaitGroup
		sem      = make(chan struct{}, 4)
	)
	budget.Store(depMaxObjects)
	for _, r := range targets {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			var fs []DeprecationFinding
			n, problem := 0, ""
			cont := ""
			for page := 1; ; page++ {
				l, err := env.list(ctx, r, cont, depPageSize)
				if err != nil {
					problem = problemText(err)
					break
				}
				n += len(l.Items)
				for _, it := range l.Items {
					fs = append(fs, objectUses(r, it)...)
				}
				cont = l.Continue
				left := budget.Add(-int64(len(l.Items)))
				if cont == "" {
					break
				}
				if page >= depMaxPages || left <= 0 {
					problem = fmt.Sprintf("only the first %d objects were read", n)
					break
				}
			}
			mu.Lock()
			defer mu.Unlock()
			objects += n
			out = append(out, fs...)
			if problem == "" || n > 0 {
				readKind++
			}
			if problem != "" {
				problems[problem] = append(problems[problem], r.Display())
			}
		}()
	}
	wg.Wait()
	st.Checked = fmt.Sprintf("%s of %s", depCount(objects, "object", "objects"), depCount(readKind, "kind", "kinds"))
	var reasons []string
	for p := range problems {
		reasons = append(reasons, p)
	}
	sort.Strings(reasons)
	var parts []string
	for _, p := range reasons {
		ks := problems[p]
		sort.Strings(ks)
		parts = append(parts, strings.Join(ks, ", ")+": "+p)
	}
	st.Problem = strings.Join(parts, "; ")
	return out, st
}

// ---- API server metric -----------------------------------------------------------

// DeprecatedRequest is one series of apiserver_requested_deprecated_apis.
type DeprecatedRequest struct{ Group, Version, Resource, Subresource, RemovedRelease string }

var labelRe = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

// ParseDeprecatedRequests reads the series of the metric in the text format.
func ParseDeprecatedRequests(raw []byte) []DeprecatedRequest {
	const name = "apiserver_requested_deprecated_apis{"
	var out []DeprecatedRequest
	seen := map[DeprecatedRequest]bool{}
	for line := range bytes.Lines(raw) {
		s := strings.TrimSpace(string(line))
		if !strings.HasPrefix(s, name) {
			continue
		}
		end := strings.LastIndex(s, "}")
		if end < 0 {
			continue
		}
		if v := strings.Fields(s[end+1:]); len(v) > 0 {
			if f, err := strconv.ParseFloat(v[0], 64); err == nil && f == 0 {
				continue
			}
		}
		var r DeprecatedRequest
		for _, m := range labelRe.FindAllStringSubmatch(s[len(name):end], -1) {
			switch m[1] {
			case "group":
				r.Group = m[2]
			case "version":
				r.Version = m[2]
			case "resource":
				r.Resource = m[2]
			case "subresource":
				r.Subresource = m[2]
			case "removed_release":
				r.RemovedRelease = m[2]
			}
		}
		if r.Resource == "" || seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out
}

func checkDeprecatedMetric(ctx context.Context, env depEnv) ([]DeprecationFinding, SourceStatus) {
	st := SourceStatus{Name: "API server metric (who requests a deprecated API)"}
	raw, err := env.metrics(ctx)
	if err != nil {
		st.Problem = problemText(err)
		return nil, st
	}
	var out []DeprecationFinding
	for _, r := range ParseDeprecatedRequests(raw) {
		api, ok := lookupByResource(r.Group, r.Version, r.Resource)
		if !ok {
			api = APIDeprecation{Group: r.Group, Version: r.Version, Kind: r.Resource}
			api.Removed, _ = ParseMinorVersion(r.RemovedRelease)
		}
		req := r.Resource
		if r.Subresource != "" {
			req += "/" + r.Subresource
		}
		out = append(out, DeprecationFinding{Source: DepFromMetric, API: api, Kind: api.Kind, Requested: req})
	}
	if len(out) == 0 {
		st.Checked = "no request to a deprecated API since the API server started"
	} else {
		st.Checked = depCount(len(out), "deprecated API", "deprecated APIs") + " still requested since the API server started"
	}
	return out, st
}

// lookupByResource finds a table row by the plural resource name the metric uses.
func lookupByResource(group, version, resource string) (APIDeprecation, bool) {
	for _, d := range apiDeprecations {
		if d.Group == group && d.Version == version && strings.ToLower(Plural(d.Kind)) == resource {
			return d, true
		}
	}
	return APIDeprecation{}, false
}

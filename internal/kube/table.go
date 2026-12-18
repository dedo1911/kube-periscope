package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

// Column is a table column as printed by kubectl.
type Column struct {
	Name     string
	Type     string
	Priority int32 // 0: always shown, >0: only in wide mode
}

// Row is one object of a table.
type Row struct {
	Name      string
	Namespace string
	UID       string
	Version   string // resource version
	Created   time.Time
	Labels    map[string]string
	Cells     []string
	Deleting  bool // it has a deletion timestamp

	Containers []ContainerState // of a pod, nil for other resources
}

// Key identifies the row's object: "namespace/name" or "name".
func (r Row) Key() string {
	if r.Namespace == "" {
		return r.Name
	}
	return r.Namespace + "/" + r.Name
}

// Table is the server-side rendering of a list (the same columns kubectl
// get prints, including a CRD's additionalPrinterColumns).
type Table struct {
	Columns         []Column
	Rows            []Row
	ResourceVersion string
}

// apiPath is the collection URL for r in namespace ns ("" = all).
func apiPath(r Resource, ns string) string {
	var b strings.Builder
	if r.Group == "" {
		b.WriteString("/api/" + r.Version)
	} else {
		b.WriteString("/apis/" + r.Group + "/" + r.Version)
	}
	if r.Namespaced && ns != "" {
		b.WriteString("/namespaces/" + ns)
	}
	b.WriteString("/" + r.Name)
	return b.String()
}

const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"

// ListTable fetches the table for r in namespace ns ("" = all namespaces).
func (c *Client) ListTable(ctx context.Context, r Resource, ns string) (*Table, error) {
	return c.ListTableSelected(ctx, r, ns, "")
}

// ListTableSelected is ListTable limited by a field selector ("" = all).
func (c *Client) ListTableSelected(ctx context.Context, r Resource, ns, fieldSelector string) (*Table, error) {
	raw, err := c.tableRequest(r, ns, fieldSelector).Do(ctx).Raw()
	if err != nil {
		return nil, err
	}
	return parseTable(raw, r.Is("", "pods"))
}

// tableRequest asks for the collection rendered as a table.
func (c *Client) tableRequest(r Resource, ns, fieldSelector string) *rest.Request {
	include := "Metadata"
	if r.Is("", "pods") {
		include = "Object" // the state of each container is only there
	}
	req := c.Core.CoreV1().RESTClient().Get().
		AbsPath(apiPath(r, ns)).
		SetHeader("Accept", tableAccept).
		Param("includeObject", include)
	if fieldSelector != "" {
		req = req.Param("fieldSelector", fieldSelector)
	}
	return req
}

// parseTable decodes a Table; pods tells that its rows embed whole pods.
func parseTable(raw []byte, pods bool) (*Table, error) {
	var mt metav1.Table
	if err := json.Unmarshal(raw, &mt); err != nil {
		return nil, err
	}
	if mt.Kind != "Table" {
		return nil, fmt.Errorf("server did not return a table (kind %q)", mt.Kind)
	}
	t := &Table{ResourceVersion: mt.ResourceVersion}
	for _, c := range mt.ColumnDefinitions {
		t.Columns = append(t.Columns, Column{Name: c.Name, Type: c.Type, Priority: c.Priority})
	}
	for _, r := range mt.Rows {
		row := Row{Cells: make([]string, len(r.Cells))}
		for i, v := range r.Cells {
			row.Cells[i] = cellString(v)
		}
		if len(r.Object.Raw) > 0 {
			var pm metav1.PartialObjectMetadata
			if json.Unmarshal(r.Object.Raw, &pm) == nil {
				row.Name, row.Namespace = pm.Name, pm.Namespace
				row.UID, row.Version = string(pm.UID), pm.ResourceVersion
				row.Created = pm.CreationTimestamp.Time
				row.Labels = pm.Labels
				row.Deleting = pm.DeletionTimestamp != nil
			}
			if pods {
				row.Containers = podContainerStates(r.Object.Raw)
			}
		}
		if row.Name == "" && len(row.Cells) > 0 {
			row.Name = row.Cells[0]
		}
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

func cellString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	case bool:
		return fmt.Sprintf("%t", x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

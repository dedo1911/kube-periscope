package kube

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// SecretDoc is a secret being edited with its values decoded.
type SecretDoc struct {
	Namespace, Name string
	Type            string
	Immutable       bool
	Binary          []string // keys whose values are not text: left as they are

	version string            // resource version, to notice changes made meanwhile
	values  map[string]string // the text values as last read
}

// SecretDoc reads a secret to edit it.
func (c *Client) SecretDoc(ctx context.Context, ns, name string) (*SecretDoc, error) {
	s, err := c.Core.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return secretDoc(s), nil
}

func secretDoc(s *corev1.Secret) *SecretDoc {
	d := &SecretDoc{Namespace: s.Namespace, Name: s.Name, Type: string(s.Type), version: s.ResourceVersion,
		Immutable: s.Immutable != nil && *s.Immutable, values: map[string]string{}}
	for _, v := range decodeSecret(s) {
		if v.Binary {
			d.Binary = append(d.Binary, v.Key)
		} else {
			d.values[v.Key] = v.Value
		}
	}
	return d
}

// Text is the document to edit: a YAML map of the decoded values.
func (d *SecretDoc) Text() (string, error) {
	var b strings.Builder
	b.WriteString("# Decoded values of this secret: they are encoded again when it is saved.\n")
	if len(d.Binary) > 0 {
		b.WriteString("# Binary values, not shown and left as they are: " + strings.Join(d.Binary, ", ") + "\n")
	}
	keys := make([]string, 0, len(d.values))
	for k := range d.values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		line, err := secretLine(k, d.values[k])
		if err != nil {
			return "", err
		}
		b.WriteString(line)
	}
	return b.String(), nil
}

// secretLine writes a key so that reading it gives back exactly the value:
// as a block of text when it has several lines, unless that would lose
// something (spaces at the end, carriage returns).
func secretLine(key, value string) (string, error) {
	styles := []yaml.Style{0, yaml.DoubleQuotedStyle}
	if strings.Contains(value, "\n") {
		styles = []yaml.Style{yaml.LiteralStyle, yaml.DoubleQuotedStyle}
	}
	for _, st := range styles {
		n := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: st},
		}}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if enc.Encode(n) != nil || enc.Close() != nil {
			continue
		}
		if back, err := parseSecret(b.String()); err == nil && len(back) == 1 && back[key] == value {
			return b.String(), nil
		}
	}
	return "", fmt.Errorf("the value of %s cannot be shown as text", key)
}

// parseSecret reads the edited document. The values are taken as written:
// 5432, true and 2024-01-01 are text here.
func parseSecret(text string) (map[string]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	out := map[string]string{}
	if len(doc.Content) == 0 {
		return out, nil // only comments
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return out, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("write one key: value per line")
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if _, ok := out[k.Value]; ok {
			return nil, fmt.Errorf("invalid YAML: line %d: the key %s is there twice", k.Line, k.Value)
		}
		if v.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("invalid YAML: line %d: the value of %s must be text: put it between quotes, or below \"%s: |\"", v.Line, k.Value, k.Value)
		}
		out[k.Value] = v.Value
	}
	return out, nil
}

// patch is the merge patch from the values read to those of text, nil when
// nothing changed.
func (d *SecretDoc) patch(text string) ([]byte, map[string]string, error) {
	now, err := parseSecret(text)
	if err != nil {
		return nil, nil, err
	}
	data := map[string]any{}
	for k, v := range now {
		for _, b := range d.Binary {
			if k == b {
				return nil, nil, fmt.Errorf("%s holds a binary value: edit the YAML of the secret to replace it", k)
			}
		}
		if old, ok := d.values[k]; !ok || old != v {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
	}
	for k := range d.values {
		if _, ok := now[k]; !ok {
			data[k] = nil // removed
		}
	}
	if len(data) == 0 {
		return nil, now, nil
	}
	p, err := json.Marshal(map[string]any{
		// With the version the server refuses to overwrite a newer secret.
		"metadata": map[string]any{"resourceVersion": d.version},
		"data":     data,
	})
	return p, now, err
}

// SaveSecretDoc writes the edited values: only the keys that changed. With
// force a secret changed meanwhile is written all the same. It returns the
// secret as it is now.
func (c *Client) SaveSecretDoc(ctx context.Context, d *SecretDoc, text string, force bool) (*SecretDoc, error) {
	if err := c.checkWrite(); err != nil {
		return nil, err
	}
	p, _, err := d.patch(text)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return d, nil
	}
	if force {
		var m map[string]any
		if err := json.Unmarshal(p, &m); err != nil {
			return nil, err
		}
		delete(m, "metadata")
		if p, err = json.Marshal(m); err != nil {
			return nil, err
		}
	}
	s, err := c.Core.CoreV1().Secrets(d.Namespace).Patch(ctx, d.Name, types.MergePatchType, p, metav1.PatchOptions{FieldManager: "kscope"})
	if err != nil {
		return nil, err
	}
	return secretDoc(s), nil
}

// CheckSecretText reports what is wrong with an edited document.
func (d *SecretDoc) CheckSecretText(text string) error {
	_, _, err := d.patch(text)
	return err
}

package ui

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The space of claims and volumes.

// How full a volume is when it deserves attention.
const (
	volumeFilling = 0.75
	volumeFull    = 0.9
)

func isVolume(r kube.Resource) bool {
	return r.Is("", "persistentvolumeclaims") || r.Is("", "persistentvolumes")
}

// volumeColumns are the columns of the space in the lists of claims and
// volumes; "-" is a volume that nobody measures.
func (l *listTab) volumeColumns() []column {
	mt := l.metrics
	col := func(name string, value func(v *kube.VolumeUsage) float64, text func(f float64) string) column {
		get := func(r kube.Row) float64 {
			if v := mt[r.Key()].Volume; v != nil {
				return value(v)
			}
			return -1
		}
		return column{name: name, sortKey: get, cell: func(r kube.Row) string {
			if f := get(r); f >= 0 {
				return text(f)
			}
			return "-"
		}}
	}
	size := func(f float64) string { return kube.FormatMem(int64(f)) }
	cols := []column{
		col("Used", func(v *kube.VolumeUsage) float64 { return float64(v.Used) }, size),
		col("Available", func(v *kube.VolumeUsage) float64 { return float64(v.Available) }, size),
		col("Use%", (*kube.VolumeUsage).Fraction, func(f float64) string { return bar(f, 8) }),
	}
	if l.wide {
		cols = append(cols, col("Inodes%", (*kube.VolumeUsage).InodeFraction, func(f float64) string { return pct(f, 1) }))
	}
	return cols
}

// spaceSection is the space of a claim, or of the claim bound to a volume.
func spaceSection(ctx context.Context, c *kube.Client, obj *unstructured.Unstructured) dashSection {
	ns, claim := obj.GetNamespace(), obj.GetName()
	if obj.GetKind() == "PersistentVolume" {
		ns, _, _ = unstructured.NestedString(obj.Object, "spec", "claimRef", "namespace")
		claim, _, _ = unstructured.NestedString(obj.Object, "spec", "claimRef", "name")
		if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "Bound" {
			claim = ""
		}
	}
	sec := dashSection{title: "Space"}
	note := func(s string) dashSection {
		sec.lines = append(sec.lines, dashLine{text: styleDim.Render(s), wrap: true})
		return sec
	}
	if claim == "" {
		return note("not known: the volume is not bound to a claim")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	us, err := c.ClaimUsage(ctx, ns, claim)
	if err != nil {
		return note("not known: " + kube.FirstLine(err.Error()))
	}
	u, ok := us[ns+"/"+claim]
	if !ok {
		return note("not known: only volumes mounted by a running pod are measured, and not by every driver")
	}
	sec.lines = append(sec.lines, dashLine{text: kv("used", fmt.Sprintf("%s  %s of %s, %s available",
		usageBar(u.Fraction()), kube.FormatMem(u.Used), kube.FormatMem(u.Capacity), kube.FormatMem(u.Available)))})
	if f := u.InodeFraction(); f >= 0 {
		sec.lines = append(sec.lines, dashLine{text: kv("inodes", fmt.Sprintf("%s  %d of %d", usageBar(f), u.InodesUsed, u.Inodes))})
	}
	return sec
}

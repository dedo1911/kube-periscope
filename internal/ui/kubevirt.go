package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// KubeVirt and CDI: the operators, virtual machines with their instance
// (node, IP, guest OS, size), data volumes; start, stop and restart.

const kubevirtGroup = "kubevirt.io"

func loadKubeVirt(ctx context.Context, env dashEnv) ([]dashSection, error) {
	vmR, ok := findKind(env.catalog, kubevirtGroup, "VirtualMachine")
	if !ok {
		return nil, fmt.Errorf("KubeVirt CRDs not found")
	}
	var secs []dashSection

	ops := dashSection{title: "Operators"}
	for _, k := range []struct{ group, kind string }{{kubevirtGroup, "KubeVirt"}, {"cdi.kubevirt.io", "CDI"}} {
		r, ok := findKind(env.catalog, k.group, k.kind)
		if !ok {
			continue
		}
		items, _ := env.c.List(ctx, r, "")
		for _, it := range items {
			phase := str(it.Object, "status", "phase")
			bad := []string{}
			for _, c := range condsAt(it.Object, "status", "conditions") {
				if (c.Type == "Available" && c.Status != "True") || ((c.Type == "Degraded") && c.Status == "True") {
					bad = append(bad, c.Type+": "+c.Message)
				}
			}
			ok := phase == "Deployed" && len(bad) == 0
			ops.lines = append(ops.lines, dashLine{
				text: fmt.Sprintf("%s %-9s %-35s %-10s %s %s", okBad(ok, map[bool]string{true: "✓", false: "✗"}[ok]), k.kind, trunc(nsName(it), 35),
					phase, styleDim.Render(str(it.Object, "status", "observedKubeVirtVersion")+str(it.Object, "status", "observedVersion")),
					styleErr.Render(trunc(strings.Join(bad, " · "), 70))),
				act: openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	secs = append(secs, ops)

	vms, err := env.c.List(ctx, vmR, env.ns)
	if err != nil {
		return nil, err
	}
	vmis := map[string]unstructured.Unstructured{}
	if r, ok := findKind(env.catalog, kubevirtGroup, "VirtualMachineInstance"); ok {
		items, _ := env.c.List(ctx, r, env.ns)
		for _, it := range items {
			vmis[nsName(it)] = it
		}
	}
	running := 0
	vmSec := dashSection{title: "Virtual machines · status, run strategy, node, IP, size, guest · S start, O stop, R restart"}
	for _, vm := range vms {
		status := str(vm.Object, "status", "printableStatus")
		strategy := str(vm.Object, "spec", "runStrategy")
		if strategy == "" {
			if run, found, _ := unstructured.NestedBool(vm.Object, "spec", "running"); found {
				strategy = map[bool]string{true: "Always", false: "Halted"}[run]
			}
		}
		st := styleWarn
		switch status {
		case "Running":
			st = styleOK
			running++
		case "Stopped":
			st = styleDim
		case "CrashLoopBackOff", "ErrorUnschedulable", "ErrImagePull", "ImagePullBackOff", "ErrorPvcNotFound", "DataVolumeError", "Unknown":
			st = styleErr
		}
		node, ip, guest := "-", "-", ""
		if vmi, ok := vmis[nsName(vm)]; ok && status != "Stopped" {
			node = orDash(str(vmi.Object, "status", "nodeName"))
			for _, ifc := range mapsAt(vmi.Object, "status", "interfaces") {
				if a := str(ifc, "ipAddress"); a != "" {
					ip = a
					break
				}
			}
			guest = str(vmi.Object, "status", "guestOSInfo", "prettyName")
		}
		vmSec.lines = append(vmSec.lines, dashLine{
			text: fmt.Sprintf("%-40s %s %-8s %-12s %-15s %-14s %s", trunc(nsName(vm), 40), st.Render(fmt.Sprintf("%-18s", trunc(orDash(status), 18))),
				trunc(orDash(strategy), 8), trunc(node, 12), trunc(ip, 15), trunc(vmSize(vm.Object), 14), styleDim.Render(trunc(guest, 40))),
			act: openObject(vmR, vm.GetNamespace(), vm.GetName()),
		})
	}
	vmSec.title = fmt.Sprintf("Virtual machines · %d, %d running · status, run strategy, node, IP, size, guest · S start, O stop, R restart", len(vms), running)
	secs = append(secs, vmSec)

	if r, ok := findKind(env.catalog, "cdi.kubevirt.io", "DataVolume"); ok {
		dvs, _ := env.c.List(ctx, r, env.ns)
		if len(dvs) > 0 {
			sec := dashSection{title: "Data volumes · phase, progress, source, claim"}
			for _, dv := range dvs {
				phase := str(dv.Object, "status", "phase")
				source := ""
				for k := range mapAt(dv.Object, "spec", "source") {
					source = k
				}
				if source == "" {
					source = str(dv.Object, "spec", "sourceRef", "kind")
				}
				good := phase == "Succeeded"
				failed := strings.Contains(phase, "Failed") || phase == "Unknown"
				st := styleWarn
				if good {
					st = styleOK
				} else if failed {
					st = styleErr
				}
				size := str(dv.Object, "spec", "storage", "resources", "requests", "storage")
				if size == "" {
					size = str(dv.Object, "spec", "pvc", "resources", "requests", "storage")
				}
				sec.lines = append(sec.lines, dashLine{
					text: fmt.Sprintf("%-40s %s %7s  %-10s %-8s %s", trunc(nsName(dv), 40), st.Render(fmt.Sprintf("%-22s", trunc(orDash(phase), 22))),
						str(dv.Object, "status", "progress"), trunc(orDash(source), 10), size, styleDim.Render(str(dv.Object, "status", "claimName"))),
					act: openObject(r, dv.GetNamespace(), dv.GetName()),
				})
			}
			secs = append(secs, sec)
		}
	}
	return secs, nil
}

// vmSize describes CPU and memory, or the instance type.
func vmSize(o map[string]any) string {
	if it := str(o, "spec", "instancetype", "name"); it != "" {
		return it
	}
	dom := mapAt(o, "spec", "template", "spec", "domain")
	cpu := max(i64(dom, "cpu", "cores"), 1) * max(i64(dom, "cpu", "sockets"), 1) * max(i64(dom, "cpu", "threads"), 1)
	mem := str(dom, "memory", "guest")
	if mem == "" {
		mem = str(dom, "resources", "requests", "memory")
	}
	return fmt.Sprintf("%d vCPU %s", cpu, mem)
}

func isKubeVirtVM(r kube.Resource) bool {
	return r.Group == kubevirtGroup && r.Kind == "VirtualMachine"
}

// vmAction starts, stops or restarts a VM through the KubeVirt subresource API.
func (m *Model) vmAction(r kube.Resource, row kube.Row, verb string) tea.Cmd {
	c := m.client
	path := fmt.Sprintf("/apis/subresources.kubevirt.io/v1/namespaces/%s/virtualmachines/%s/%s", row.Namespace, row.Name, verb)
	label := strings.ToUpper(verb[:1]) + verb[1:]
	m.overlay = newConfirm(label+" virtual machine "+row.Namespace+"/"+row.Name+"?", label, func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(20 * time.Second)
			defer cancel()
			if err := c.PutSubresource(ctx, path); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{row.Name + ": " + verb + " requested", false}
		}
	})
	return nil
}

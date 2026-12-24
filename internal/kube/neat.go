package kube

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// NeatYAML renders an object as its author would have written it, as
// kubectl-neat does: without the status, what the server and the controllers
// add, and the fields of the common kinds that have their default value. It is
// for reading: it must not be written back.
func NeatYAML(u *unstructured.Unstructured) (string, error) {
	o := u.DeepCopy()
	obj := o.Object
	delete(obj, "status")
	meta := map[string]any{}
	for _, k := range []string{"name", "namespace", "labels", "annotations"} {
		if v, ok := sub(obj, "metadata")[k]; ok {
			meta[k] = v
		}
	}
	obj["metadata"] = meta
	if as := sub(meta, "annotations"); as != nil {
		for _, a := range []string{"kubectl.kubernetes.io/last-applied-configuration", "deployment.kubernetes.io/revision", "deprecated.daemonset.template.generation"} {
			delete(as, a)
		}
		dropEmpty(meta, "annotations")
	}
	spec := sub(obj, "spec")
	switch gk := o.GroupVersionKind().GroupKind(); gk.String() {
	case "Pod":
		neatPod(spec)
		neatScheduled(spec)
	case "ReplicationController", "ReplicaSet.apps":
		neatTemplate(spec)
	case "Deployment.apps":
		dropDefaults(spec, map[string]any{"progressDeadlineSeconds": 600, "revisionHistoryLimit": 10,
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}}})
		neatTemplate(spec)
	case "StatefulSet.apps":
		dropDefaults(spec, map[string]any{"podManagementPolicy": "OrderedReady", "revisionHistoryLimit": 10,
			"updateStrategy":                       map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": 0}},
			"persistentVolumeClaimRetentionPolicy": map[string]any{"whenDeleted": "Retain", "whenScaled": "Retain"}})
		for _, c := range subs(spec, "volumeClaimTemplates") {
			delete(c, "status")
			dropDefaults(sub(c, "metadata"), map[string]any{"creationTimestamp": nil})
			dropDefaults(sub(c, "spec"), map[string]any{"volumeMode": "Filesystem"})
		}
		neatTemplate(spec)
	case "DaemonSet.apps":
		dropDefaults(spec, map[string]any{"revisionHistoryLimit": 10,
			"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": 0, "maxUnavailable": 1}}})
		neatTemplate(spec)
	case "Job.batch":
		neatJob(spec)
		neatJobLabels(meta)
	case "CronJob.batch":
		dropDefaults(spec, map[string]any{"concurrencyPolicy": "Allow", "suspend": false, "successfulJobsHistoryLimit": 3, "failedJobsHistoryLimit": 1})
		job := sub(spec, "jobTemplate")
		dropDefaults(sub(job, "metadata"), map[string]any{"creationTimestamp": nil})
		dropEmpty(job, "metadata")
		neatJob(sub(job, "spec"))
	case "Service":
		neatService(spec)
	case "PersistentVolumeClaim", "PersistentVolume":
		dropDefaults(spec, map[string]any{"volumeMode": "Filesystem"})
	case "Namespace":
		dropDefaults(sub(meta, "labels"), map[string]any{"kubernetes.io/metadata.name": o.GetName()})
		dropEmpty(meta, "labels")
		dropDefaults(spec, map[string]any{"finalizers": []any{"kubernetes"}})
		dropEmpty(obj, "spec")
	case "Secret":
		dropDefaults(obj, map[string]any{"type": "Opaque"})
	}
	b, err := yaml.Marshal(obj)
	return string(b), err
}

// sub is the map at a field, nil when there is none; a nil map can be read
// and have keys deleted.
func sub(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// subs are the maps in the list at a field.
func subs(m map[string]any, key string) []map[string]any {
	l, _ := m[key].([]any)
	var out []map[string]any
	for _, v := range l {
		if x, ok := v.(map[string]any); ok {
			out = append(out, x)
		}
	}
	return out
}

// dropDefaults removes the fields that have the value given.
func dropDefaults(m map[string]any, defaults map[string]any) {
	for k, d := range defaults {
		if v, ok := m[k]; ok && sameValue(v, d) {
			delete(m, k)
		}
	}
}

// sameValue compares decoded values; numbers may have any type.
func sameValue(a, b any) bool {
	switch a := a.(type) {
	case map[string]any:
		bm, ok := b.(map[string]any)
		if !ok || len(a) != len(bm) {
			return false
		}
		for k, v := range a {
			if w, ok := bm[k]; !ok || !sameValue(v, w) {
				return false
			}
		}
		return true
	case int64, float64:
		switch b.(type) {
		case int, int64, float64:
			return fmt.Sprint(a) == fmt.Sprint(b)
		}
		return false
	}
	return reflect.DeepEqual(a, b)
}

// dropEmpty removes fields left empty. Only for those where empty and missing
// mean the same: "emptyDir: {}" or "podSelector: {}" say something.
func dropEmpty(m map[string]any, keys ...string) {
	for _, k := range keys {
		switch v := m[k].(type) {
		case map[string]any:
			if len(v) == 0 {
				delete(m, k)
			}
		case []any:
			if len(v) == 0 {
				delete(m, k)
			}
		}
	}
}

func neatTemplate(spec map[string]any) {
	t := sub(spec, "template")
	dropDefaults(sub(t, "metadata"), map[string]any{"creationTimestamp": nil})
	dropEmpty(t, "metadata")
	neatPod(sub(t, "spec"))
}

func neatJob(spec map[string]any) {
	// One without the other means something else (a work queue).
	if sameValue(spec["completions"], 1) && sameValue(spec["parallelism"], 1) {
		delete(spec, "completions")
		delete(spec, "parallelism")
	}
	manual, _ := spec["manualSelector"].(bool)
	if !manual {
		delete(spec, "selector") // made by the server, with the labels
		neatJobLabels(sub(sub(spec, "template"), "metadata"))
	}
	dropDefaults(spec, map[string]any{"backoffLimit": 6, "completionMode": "NonIndexed", "suspend": false,
		"manualSelector": false, "podReplacementPolicy": "TerminatingOrFailed"})
	neatTemplate(spec)
}

func neatJobLabels(meta map[string]any) {
	for _, l := range []string{"controller-uid", "job-name", "batch.kubernetes.io/controller-uid", "batch.kubernetes.io/job-name"} {
		delete(sub(meta, "labels"), l)
	}
	dropEmpty(meta, "labels")
}

func neatService(spec map[string]any) {
	if spec["clusterIP"] != "None" { // a headless service says so
		delete(spec, "clusterIP")
	}
	delete(spec, "clusterIPs")
	if spec["ipFamilyPolicy"] == "SingleStack" {
		delete(spec, "ipFamilies")
	}
	dropDefaults(spec, map[string]any{"ipFamilyPolicy": "SingleStack", "internalTrafficPolicy": "Cluster", "externalTrafficPolicy": "Cluster",
		"sessionAffinity": "None", "type": "ClusterIP", "allocateLoadBalancerNodePorts": true})
	for _, p := range subs(spec, "ports") {
		dropDefaults(p, map[string]any{"protocol": "TCP", "targetPort": p["port"]})
	}
}

func neatPod(spec map[string]any) {
	if spec["serviceAccount"] == spec["serviceAccountName"] {
		delete(spec, "serviceAccount") // the old name of the same field
	}
	dropDefaults(spec, map[string]any{"restartPolicy": "Always", "dnsPolicy": "ClusterFirst", "schedulerName": "default-scheduler",
		"terminationGracePeriodSeconds": 30, "enableServiceLinks": true, "securityContext": map[string]any{}})
	for _, list := range []string{"initContainers", "containers", "ephemeralContainers"} {
		for _, c := range subs(spec, list) {
			neatContainer(c)
		}
	}
	for _, v := range subs(spec, "volumes") {
		for _, src := range []string{"configMap", "secret", "projected", "downwardAPI"} {
			dropDefaults(sub(v, src), map[string]any{"defaultMode": 420})
		}
		dropDefaults(sub(v, "hostPath"), map[string]any{"type": ""})
	}
}

func neatContainer(c map[string]any) {
	image, _ := c["image"].(string)
	dropDefaults(c, map[string]any{"terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File",
		"imagePullPolicy": defaultPullPolicy(image), "resources": map[string]any{}, "securityContext": map[string]any{}})
	for _, p := range subs(c, "ports") {
		dropDefaults(p, map[string]any{"protocol": "TCP"})
	}
	for _, e := range subs(c, "env") {
		dropDefaults(sub(sub(e, "valueFrom"), "fieldRef"), map[string]any{"apiVersion": "v1"})
	}
	http := map[string]any{"scheme": "HTTP"}
	for _, k := range []string{"livenessProbe", "readinessProbe", "startupProbe"} {
		p := sub(c, k)
		dropDefaults(p, map[string]any{"timeoutSeconds": 1, "periodSeconds": 10, "successThreshold": 1, "failureThreshold": 3})
		dropDefaults(sub(p, "httpGet"), http)
	}
	for _, k := range []string{"postStart", "preStop"} {
		dropDefaults(sub(sub(sub(c, "lifecycle"), k), "httpGet"), http)
	}
}

// defaultPullPolicy is the one the server sets for an image.
func defaultPullPolicy(image string) string {
	if strings.Contains(image, "@") {
		return "IfNotPresent"
	}
	name := image[strings.LastIndex(image, "/")+1:]
	if _, tag, ok := strings.Cut(name, ":"); !ok || tag == "latest" {
		return "Always"
	}
	return "IfNotPresent"
}

// neatScheduled removes what admission and the scheduler add to a pod.
func neatScheduled(spec map[string]any) {
	delete(spec, "nodeName")
	dropDefaults(spec, map[string]any{"serviceAccountName": "default", "priority": 0, "preemptionPolicy": "PreemptLowerPriority"})
	token := func(key string) func(any) bool {
		return func(v any) bool {
			m, _ := v.(map[string]any)
			name, _ := m["name"].(string)
			return strings.HasPrefix(name, "kube-api-access-") && m[key] != nil
		}
	}
	filter := func(m map[string]any, key string, drop func(any) bool) {
		if l, ok := m[key].([]any); ok {
			m[key] = slices.DeleteFunc(l, drop)
			dropEmpty(m, key)
		}
	}
	filter(spec, "volumes", token("projected"))
	for _, list := range []string{"initContainers", "containers", "ephemeralContainers"} {
		for _, c := range subs(spec, list) {
			filter(c, "volumeMounts", token("mountPath"))
		}
	}
	filter(spec, "tolerations", func(v any) bool {
		for _, k := range []string{"not-ready", "unreachable"} {
			if sameValue(v, map[string]any{"key": "node.kubernetes.io/" + k, "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": 300}) {
				return true
			}
		}
		return false
	})
}

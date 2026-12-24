package kube

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func TestNeatYAML(t *testing.T) {
	for name, x := range map[string]struct{ in, want string }{
		"deployment": {`
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: x
  uid: u
  resourceVersion: "5"
  generation: 2
  creationTimestamp: "2026-01-01T00:00:00Z"
  labels: {app: web}
  annotations: {deployment.kubernetes.io/revision: "3", kubectl.kubernetes.io/last-applied-configuration: "{}"}
spec:
  replicas: 1
  progressDeadlineSeconds: 600
  revisionHistoryLimit: 3
  selector: {matchLabels: {app: web}}
  strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 25%, maxUnavailable: 25%}}
  template:
    metadata: {creationTimestamp: null, labels: {app: web}}
    spec:
      restartPolicy: Always
      dnsPolicy: ClusterFirst
      schedulerName: default-scheduler
      securityContext: {}
      serviceAccount: bot
      serviceAccountName: bot
      terminationGracePeriodSeconds: 30
      containers:
      - name: a
        image: reg:5000/web
        imagePullPolicy: Always
        ports: [{containerPort: 80, protocol: TCP}, {containerPort: 53, protocol: UDP}]
        resources: {}
        livenessProbe: {httpGet: {path: /, port: 80, scheme: HTTP}, failureThreshold: 3, periodSeconds: 5, successThreshold: 1, timeoutSeconds: 1}
        terminationMessagePath: /dev/termination-log
        terminationMessagePolicy: File
      - name: b
        image: web:1
        imagePullPolicy: Always
      volumes: [{name: tmp, emptyDir: {}}, {name: c, configMap: {name: c, defaultMode: 420}}]
status: {replicas: 1}
`, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: x, labels: {app: web}}
spec:
  replicas: 1
  revisionHistoryLimit: 3
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      serviceAccountName: bot
      containers:
      - name: a
        image: reg:5000/web
        ports: [{containerPort: 80}, {containerPort: 53, protocol: UDP}]
        livenessProbe: {httpGet: {path: /, port: 80}, periodSeconds: 5}
      - name: b
        image: web:1
        imagePullPolicy: Always
      volumes: [{name: tmp, emptyDir: {}}, {name: c, configMap: {name: c}}]
`},
		"pod": {`
apiVersion: v1
kind: Pod
metadata: {name: p, ownerReferences: [{name: rs}]}
spec:
  nodeName: n1
  priority: 0
  serviceAccountName: default
  tolerations:
  - {key: node.kubernetes.io/not-ready, operator: Exists, effect: NoExecute, tolerationSeconds: 300}
  - {key: gpu, operator: Exists}
  containers: [{name: a, image: "a:1", volumeMounts: [{name: kube-api-access-x, mountPath: /var/run}]}]
  volumes: [{name: kube-api-access-x, projected: {defaultMode: 420}}]
`, `
apiVersion: v1
kind: Pod
metadata: {name: p}
spec:
  tolerations: [{key: gpu, operator: Exists}]
  containers: [{name: a, image: "a:1"}]
`},
		"headless service": {`
apiVersion: v1
kind: Service
metadata: {name: s}
spec: {clusterIP: None, clusterIPs: [None], ipFamilies: [IPv4], ipFamilyPolicy: SingleStack, type: ClusterIP, sessionAffinity: None, ports: [{port: 80, targetPort: 80, protocol: TCP}, {port: 81, targetPort: http}]}
`, `
apiVersion: v1
kind: Service
metadata: {name: s}
spec: {clusterIP: None, ports: [{port: 80}, {port: 81, targetPort: http}]}
`},
		"job": {`
apiVersion: batch/v1
kind: Job
metadata: {name: j, labels: {job-name: j}}
spec:
  completions: 1
  parallelism: 1
  backoffLimit: 6
  selector: {matchLabels: {batch.kubernetes.io/controller-uid: u}}
  template: {metadata: {labels: {batch.kubernetes.io/controller-uid: u}}, spec: {restartPolicy: Never}}
`, `
apiVersion: batch/v1
kind: Job
metadata: {name: j}
spec: {template: {spec: {restartPolicy: Never}}}
`},
		"custom resource": {`
apiVersion: x.io/v1
kind: Service
metadata: {name: c, uid: u}
spec: {type: ClusterIP, empty: {}}
status: {ok: true}
`, `
apiVersion: x.io/v1
kind: Service
metadata: {name: c}
spec: {type: ClusterIP, empty: {}}
`},
	} {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(x.in), &u.Object); err != nil {
			t.Fatal(name, err)
		}
		before := u.DeepCopy()
		got, err := NeatYAML(u)
		if err != nil {
			t.Fatal(name, err)
		}
		var o map[string]any
		if err := yaml.Unmarshal([]byte(x.want), &o); err != nil {
			t.Fatal(name, err)
		}
		want, _ := yaml.Marshal(o)
		if strings.TrimSpace(got) != strings.TrimSpace(string(want)) {
			t.Errorf("%s: got\n%s\nwant\n%s", name, got, want)
		}
		if !sameValue(u.Object, before.Object) {
			t.Errorf("%s: the object was changed", name)
		}
	}
}

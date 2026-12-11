package k8sdriver

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestPodProblem(t *testing.T) {
	waiting := func(name, reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
	}
	exited := func(name, reason string, code int32) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code}}}
	}
	cases := []struct {
		name string
		pod  corev1.Pod
		want string
	}{
		{"init crash-looping after node reboot (phase still Running)", corev1.Pod{Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{waiting("litestream-restore", "CrashLoopBackOff")},
			ContainerStatuses:     []corev1.ContainerStatus{exited("app", "Unknown", 255), exited("litestream", "Unknown", 255)},
		}}, "init container litestream-restore: CrashLoopBackOff"},
		{"init done, app crashing", corev1.Pod{Status: corev1.PodStatus{
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "litestream-restore", Ready: true, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}}},
			ContainerStatuses:     []corev1.ContainerStatus{waiting("app", "CrashLoopBackOff")},
		}}, "container app: CrashLoopBackOff"},
		{"app exited", corev1.Pod{Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{exited("app", "OOMKilled", 137)},
		}}, "container app: exited (OOMKilled, code 137)"},
		{"still initialising is not a problem", corev1.Pod{Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{waiting("app", "PodInitializing")},
		}}, ""},
	}
	for _, c := range cases {
		if got := podProblem(&c.pod); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

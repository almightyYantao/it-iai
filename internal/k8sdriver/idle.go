package k8sdriver

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ScaleApp sets the project Deployment's replica count. Only the scale
// subresource changes, so the pod template (image, env, quota, volumes) is
// left exactly as the last deploy wrote it and scaling back to 1 restores
// the same pod. A missing Deployment is not an error: nothing to scale.
func (d *Deployer) ScaleApp(ctx context.Context, slug string, replicas int32) error {
	api := d.cs.AppsV1().Deployments(d.namespaceFor(slug))
	sc, err := api.GetScale(ctx, "app", metav1.GetOptions{})
	if apierr.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if sc.Spec.Replicas == replicas {
		return nil
	}
	sc.Spec.Replicas = replicas
	_, err = api.UpdateScale(ctx, "app", sc, metav1.UpdateOptions{})
	return err
}

// NodeInternalIPs returns every node's InternalIP. Traefik runs as a
// hostNetwork DaemonSet, so its metrics endpoint lives on these addresses.
func (d *Deployer) NodeInternalIPs(ctx context.Context) ([]string, error) {
	nodes, err := d.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nodes.Items {
		for _, a := range n.Status.Addresses {
			if a.Type == corev1.NodeInternalIP {
				out = append(out, a.Address)
				break
			}
		}
	}
	return out, nil
}

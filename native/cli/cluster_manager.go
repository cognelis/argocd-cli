package commands

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
)

var kubeServiceAccounts = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
var managerRBAC = schema.GroupVersion{Group: "rbac.authorization.k8s.io", Version: "v1"}

func installManagerRoles(ctx context.Context, k dynamic.Interface, system string, namespaces []string) error {
	account := &unstructured.Unstructured{}
	account.SetAPIVersion("v1")
	account.SetKind("ServiceAccount")
	account.SetName(managerAccount)
	account.SetNamespace(system)
	if _, err := k.Resource(kubeServiceAccounts).Namespace(system).Create(ctx, account, meta.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	clusterWide := len(namespaces) == 0
	if clusterWide {
		namespaces = []string{""}
	}
	for _, ns := range namespaces {
		rules := []any{map[string]any{"apiGroups": []any{"*"}, "resources": []any{"*"}, "verbs": []any{"*"}}}
		kind, roles, bindings := "Role", "roles", "rolebindings"
		if clusterWide {
			kind, roles, bindings = "ClusterRole", "clusterroles", "clusterrolebindings"
			rules = append(rules, map[string]any{"nonResourceURLs": []any{"*"}, "verbs": []any{"*"}})
		} else if ns == "" {
			return errors.New("managed namespace cannot be empty")
		}
		roleName := managerAccount + "-role"
		subject := map[string]any{"kind": "ServiceAccount", "name": managerAccount, "namespace": system}
		ref := map[string]any{"kind": kind, "apiGroup": managerRBAC.Group, "name": roleName}
		for _, obj := range []struct {
			kind, resource, name string
			fields               map[string]any
		}{
			{kind, roles, roleName, map[string]any{"rules": rules}},
			{kind + "Binding", bindings, roleName + "-binding", map[string]any{"roleRef": ref, "subjects": []any{subject}}},
		} {
			client := k.Resource(managerRBAC.WithResource(obj.resource)).Namespace(ns)
			err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
				old, err := client.Get(ctx, obj.name, meta.GetOptions{})
				create := apierrors.IsNotFound(err)
				if create {
					old = &unstructured.Unstructured{}
					old.SetAPIVersion(managerRBAC.String())
					old.SetKind(obj.kind)
					old.SetName(obj.name)
					old.SetNamespace(ns)
				} else if err != nil {
					return err
				}
				for key, v := range obj.fields {
					old.Object[key] = v
				}
				if create {
					_, err = client.Create(ctx, old, meta.CreateOptions{})
					if apierrors.IsAlreadyExists(err) {
						return apierrors.NewConflict(managerRBAC.WithResource(obj.resource).GroupResource(), obj.name, err)
					}
				} else {
					_, err = client.Update(ctx, old, meta.UpdateOptions{})
				}
				return err
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func managerServiceToken(ctx context.Context, k dynamic.Interface, ns, sa string) (string, error) {
	name := sa + "-long-lived-token"
	const owner = "kubernetes.io/service-account.name"
	const typ = "kubernetes.io/service-account-token"
	client := k.Resource(kubeSecrets).Namespace(ns)
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "type": typ}}
	obj.SetName(name)
	obj.SetNamespace(ns)
	obj.SetAnnotations(map[string]string{owner: sa})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := client.Create(ctx, obj, meta.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	var token string
	err := wait.PollUntilContextCancel(ctx, 500*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		got, err := client.Get(ctx, name, meta.GetOptions{})
		if err != nil {
			return false, err
		}
		if got.Object["type"] != typ || got.GetAnnotations()[owner] != sa {
			return false, errors.New("existing Secret does not belong to the selected service account")
		}
		s, _, err := unstructured.NestedString(got.Object, "data", "token")
		if err != nil || s == "" {
			return false, err
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return false, errors.New("invalid service account token encoding")
		}
		token = string(raw)
		return token != "", nil
	})
	return token, err
}

func uninstallManagerRoles(ctx context.Context, k dynamic.Interface) error {
	for _, obj := range []struct {
		resource schema.GroupVersionResource
		ns, name string
	}{
		{managerRBAC.WithResource("clusterrolebindings"), "", managerAccount + "-role-binding"},
		{managerRBAC.WithResource("clusterroles"), "", managerAccount + "-role"},
		{kubeServiceAccounts, "kube-system", managerAccount},
	} {
		if err := k.Resource(obj.resource).Namespace(obj.ns).Delete(ctx, obj.name, meta.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

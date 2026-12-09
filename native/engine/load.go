package engine

import "errors"

func Load() (Backend, error) {
	if Local != nil {
		return Local, nil
	}
	return nil, errors.New("this operation requires the argocd-cli-core archive for your platform from this release")
}

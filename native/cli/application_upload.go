package commands

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

// This endpoint takes a checksum before file frames. Spool only the explicitly
// selected files so a retry cannot silently change the archive.
func uploadLocalManifests(c *cobra.Command, p *profileAPI, q map[string]string) ([]map[string]any, error) {
	local, _ := c.Flags().GetString("local")
	patterns, _ := c.Flags().GetStringArray("local-include")
	root, err := os.OpenRoot(local)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := os.CreateTemp("", "argocd-cli-manifests-*.tgz")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	gz := gzip.NewWriter(io.MultiWriter(file, hash))
	tw := tar.NewWriter(gz)
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := c.Context().Err(); err != nil {
			return err
		}
		if de.IsDir() {
			if de.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !de.Type().IsRegular() {
			return nil
		}
		match := false
		for _, pattern := range patterns {
			ok, err := filepath.Match(pattern, de.Name())
			if err != nil {
				return err
			}
			if ok {
				match = true
				break
			}
		}
		if !match {
			return nil
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("manifest file changed during upload preparation")
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		h.Name = name
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		if err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, errors.New("no matching local manifests to send")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var result struct{ Manifests []string }
	err = p.client.Upload(c.Context(), applicationService+"GetManifestsWithFiles", p.token, func(send func(any) error) error {
		if err := send(map[string]any{"query": map[string]string{"name": q["name"], "appNamespace": q["appNamespace"], "checksum": hex.EncodeToString(hash.Sum(nil))}}); err != nil {
			return err
		}
		buf := make([]byte, 32*1024)
		for {
			if err := c.Context().Err(); err != nil {
				return err
			}
			n, err := file.Read(buf)
			if n > 0 {
				if err := send(map[string]any{"chunk": map[string][]byte{"chunk": buf[:n]}}); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}, &result)
	if err != nil {
		return nil, err
	}
	return parseAppManifests(result.Manifests)
}

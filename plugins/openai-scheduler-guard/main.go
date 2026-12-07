package main

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
)

//go:embed ui/index.html
var indexHTML []byte

var publisherID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func readPrivateKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("expected a PKCS#8 PEM private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("expected an Ed25519 private key")
	}
	return key, nil
}

func buildPackage(out io.Writer, keyID string, key ed25519.PrivateKey) error {
	const indexPath = "ui/index.html"
	indexDigest := sha256.Sum256(indexHTML)
	manifest, err := json.MarshalIndent(map[string]any{
		"schema_version": 1,
		"id":             "sub2api.openai-scheduler-guard",
		"name":           "OpenAI 调度保护",
		"version":        "0.1.0",
		"description":    "按真实首字冷却慢账号，遇到 429 或上游过载时优先切换到健康的空闲账号。",
		"requires": map[string]any{
			"sub2api": ">=0.2.27 <0.3.0", "recommended_sub2api_version": "0.2.27",
			"tested_sub2api_versions": []string{"0.2.27"},
			"plugin_protocol":         1, "transport_api": 1, "ui_bridge": 1,
		},
		"capabilities": []map[string]string{{"id": "openai.scheduler.guard.v1", "platform": "openai", "account_type": "all"}},
		"runtimes":     map[string]any{},
		"ui":           map[string]string{"entrypoint": indexPath},
		"files":        map[string]string{indexPath: hex.EncodeToString(indexDigest[:])},
	}, "", "  ")
	if err != nil {
		return err
	}
	signature, err := json.Marshal(map[string]string{
		"algorithm": "ed25519", "key_id": keyID,
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)),
	})
	if err != nil {
		return err
	}
	archive := zip.NewWriter(out)
	for _, entry := range []struct {
		path string
		data []byte
	}{
		{"manifest.json", manifest},
		{"signature.json", signature},
		{indexPath, indexHTML},
	} {
		file, err := archive.Create(entry.path)
		if err != nil {
			return err
		}
		if _, err := file.Write(entry.data); err != nil {
			return err
		}
	}
	return archive.Close()
}

func run() error {
	keyPath := flag.String("key", "", "PKCS#8 Ed25519 private key")
	keyID := flag.String("key-id", "account-iq-local-v1", "publisher key ID")
	output := flag.String("output", "openai-scheduler-guard-0.1.0.s2plugin", "plugin output path")
	flag.Parse()
	if *keyPath == "" || !publisherID.MatchString(*keyID) {
		return errors.New("supply -key and a valid -key-id")
	}
	key, err := readPrivateKey(*keyPath)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	if err := errors.Join(buildPackage(file, *keyID, key), file.Close()); err != nil {
		_ = os.Remove(*output)
		return err
	}
	fmt.Printf("plugins:\n  trusted_publishers:\n    %s: %q\n", *keyID, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

package main

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"embed"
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

//go:embed ui/index.html ui/questions.json
var assets embed.FS

var publisherID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func generatePrivateKey(path string) (ed25519.PrivateKey, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	err = pem.Encode(file, &pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
	return key, errors.Join(err, file.Close())
}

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

func buildPackage(w io.Writer, keyID string, key ed25519.PrivateKey) error {
	if !publisherID.MatchString(keyID) {
		return errors.New("invalid publisher key ID")
	}
	paths := []string{"ui/index.html", "ui/questions.json"}
	payload := make(map[string][]byte, len(paths))
	hashes := make(map[string]string, len(paths))
	for _, path := range paths {
		content, err := assets.ReadFile(path)
		if err != nil {
			return err
		}
		payload[path] = content
		sum := sha256.Sum256(content)
		hashes[path] = hex.EncodeToString(sum[:])
	}
	manifest := map[string]any{
		"schema_version": 1,
		"id":             "sub2api.account-iq-test",
		"name":           "账号智商测试",
		"version":        "0.1.0",
		"description":    "在账号管理中运行题目测试和 ModelTrace 指纹。",
		"requires": map[string]any{
			"sub2api":                     ">=0.2.27 <0.3.0",
			"recommended_sub2api_version": "0.2.27",
			"tested_sub2api_versions":     []string{"0.2.27"},
			"plugin_protocol":             1, "transport_api": 1, "ui_bridge": 1,
		},
		"capabilities": []map[string]string{{"id": "account.iq_test.v1", "platform": "account", "account_type": "test"}},
		"runtimes":     map[string]any{},
		"ui":           map[string]string{"entrypoint": "ui/index.html"},
		"files":        hashes,
	}
	var err error
	payload["manifest.json"], err = json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	payload["signature.json"], err = json.Marshal(map[string]string{
		"algorithm": "ed25519", "key_id": keyID,
		"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(key, payload["manifest.json"])),
	})
	if err != nil {
		return err
	}

	archive := zip.NewWriter(w)
	for _, name := range append([]string{"manifest.json", "signature.json"}, paths...) {
		entry, err := archive.Create(name)
		if err != nil {
			return err
		}
		if _, err := entry.Write(payload[name]); err != nil {
			return err
		}
	}
	return archive.Close()
}

func run() error {
	keyPath := flag.String("key", "", "PKCS#8 Ed25519 private key")
	keyID := flag.String("key-id", "account-iq-local-v1", "publisher key ID")
	generate := flag.Bool("generate-key", false, "create the key file without overwriting")
	output := flag.String("output", "account-iq-test-0.1.0.s2plugin", "plugin output path")
	flag.Parse()
	if *keyPath == "" || !publisherID.MatchString(*keyID) {
		return errors.New("supply -key and a valid -key-id")
	}
	var key ed25519.PrivateKey
	var err error
	if *generate {
		key, err = generatePrivateKey(*keyPath)
	} else {
		key, err = readPrivateKey(*keyPath)
	}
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
	fmt.Printf("%s: %q\n", *keyID, base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

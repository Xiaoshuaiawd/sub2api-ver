package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildPackage(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	var archive, second bytes.Buffer
	for _, output := range []*bytes.Buffer{&archive, &second} {
		if err := buildPackage(output, "test-publisher", key); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(archive.Bytes(), second.Bytes()) {
		t.Fatal("building with the same key and inputs did not reproduce the same archive")
	}

	zipFile, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte)
	for _, file := range zipFile.File {
		content, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		files[file.Name], err = io.ReadAll(content)
		_ = content.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	var manifest struct {
		Capabilities []struct {
			ID          string `json:"id"`
			Platform    string `json:"platform"`
			AccountType string `json:"account_type"`
		}
		Runtimes map[string]json.RawMessage
		Files    map[string]string
	}
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Capabilities) != 1 || manifest.Capabilities[0].ID != "account.iq_test.v1" ||
		manifest.Capabilities[0].Platform != "account" || manifest.Capabilities[0].AccountType != "test" ||
		manifest.Runtimes == nil || len(manifest.Runtimes) != 0 {
		t.Fatalf("invalid declarative capability or runtimes: %+v", manifest)
	}
	if len(files) != len(manifest.Files)+2 {
		t.Fatal("unexpected or missing payload files")
	}
	for _, name := range []string{"ui/index.html", "ui/questions.json"} {
		if _, exists := manifest.Files[name]; !exists {
			t.Fatalf("missing declared file %s", name)
		}
	}
	for name, hash := range manifest.Files {
		data, exists := files[name]
		sum := sha256.Sum256(data)
		if !exists || hex.EncodeToString(sum[:]) != hash {
			t.Errorf("file missing or checksum mismatch: %s", name)
		}
	}
	var sig struct {
		Algorithm string
		KeyID     string `json:"key_id"`
		Signature string
	}
	if err := json.Unmarshal(files["signature.json"], &sig); err != nil {
		t.Fatal(err)
	}
	value, err := base64.StdEncoding.DecodeString(sig.Signature)
	if err != nil || sig.Algorithm != "ed25519" || sig.KeyID != "test-publisher" ||
		!ed25519.Verify(key.Public().(ed25519.PublicKey), files["manifest.json"], value) {
		t.Fatal("manifest signature did not verify")
	}

	var catalog struct {
		Questions []struct {
			ID, Title, Kind, Prompt, Answer string
		}
	}
	if err := json.Unmarshal(files["ui/questions.json"], &catalog); err != nil {
		t.Fatal(err)
	}
	expected := map[string][2]string{
		"candy": {"question", "21"}, "pelican": {"question", ""}, "resistor": {"question", "67"},
		"connection": {"probe", ""}, "modeltrace": {"modeltrace", ""},
	}
	for _, question := range catalog.Questions {
		want, exists := expected[question.ID]
		if !exists || want != ([2]string{question.Kind, question.Answer}) || question.Title == "" ||
			(question.Kind == "question" && question.Prompt == "") {
			t.Errorf("invalid or unexpected question %q", question.ID)
		}
		delete(expected, question.ID)
	}
	if len(expected) != 0 {
		t.Errorf("missing expected questions: %v", expected)
	}
}

func TestGeneratePrivateKeyDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "publisher.pem")
	key, err := generatePrivateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("publisher key readable by other users: %v", info.Mode())
	}
	if _, err := generatePrivateKey(path); err == nil {
		t.Fatal("existing private key was overwritten")
	}
	read, err := readPrivateKey(path)
	if err != nil || !bytes.Equal(read, key) {
		t.Fatal("saved publisher key did not round-trip")
	}
}

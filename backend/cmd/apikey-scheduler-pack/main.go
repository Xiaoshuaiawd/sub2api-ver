package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

const (
	pluginID      = "sub2api.intelligent-apikey"
	pluginVersion = "0.1.0"
)

func pack(output, binaryPath, uiDir, goos, goarch, requires, signingKey, keyID string) error {
	if output == "" || binaryPath == "" || uiDir == "" || goos == "" || goarch == "" || strings.TrimSpace(requires) == "" {
		return errors.New("缺少打包参数")
	}
	if (signingKey == "") != (keyID == "") {
		return errors.New("签名私钥与 key ID 必须同时提供")
	}
	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		return err
	}
	runtimePath := "runtimes/" + goos + "-" + goarch + "/apikey-scheduler-plugin"
	files := map[string][]byte{runtimePath: binary}
	err = filepath.WalkDir(uiDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("UI 目录不能包含符号链接")
		}
		relative, err := filepath.Rel(uiDir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files["ui/"+filepath.ToSlash(relative)] = data
		return nil
	})
	if err != nil {
		return err
	}
	if _, ok := files["ui/index.html"]; !ok {
		return errors.New("UI 目录缺少 index.html")
	}
	hashes := make(map[string]string, len(files))
	for path, data := range files {
		digest := sha256.Sum256(data)
		hashes[path] = hex.EncodeToString(digest[:])
	}
	manifest := map[string]any{
		"schema_version": 1,
		"id":             pluginID, "name": "智能 APIKEY 调度", "version": pluginVersion,
		"description": "按上游成本与健康状态排序的 OpenAI APIKEY 策略插件",
		"requires": map[string]any{
			"sub2api": requires, "plugin_protocol": pluginv1.ProtocolVersion,
			"transport_api": pluginv1.TransportAPIVersion, "ui_bridge": pluginv1.UIBridgeVersion,
		},
		"capabilities": []map[string]string{{
			"id": pluginv1.SchedulingPolicyCapability, "platform": "openai", "account_type": "apikey",
		}},
		"runtimes": map[string]map[string]string{goos + "-" + goarch: {"path": runtimePath}},
		"ui":       map[string]string{"entrypoint": "ui/index.html"},
		"files":    hashes,
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if signingKey != "" {
		privateKey, err := readSigningKey(signingKey)
		if err != nil {
			return err
		}
		signature, err := json.Marshal(map[string]string{
			"algorithm": "ed25519", "key_id": keyID,
			"signature": base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, manifestBytes)),
		})
		if err != nil {
			return err
		}
		files["signature.json"] = signature
	}
	files["manifest.json"] = manifestBytes
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	target, err := os.Create(output)
	if err != nil {
		return err
	}
	writer := zip.NewWriter(target)
	for path, data := range files {
		header := &zip.FileHeader{Name: path, Method: zip.Deflate}
		if path == runtimePath {
			header.SetMode(0o755)
		} else {
			header.SetMode(0o644)
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			_ = writer.Close()
			_ = target.Close()
			return err
		}
		if _, err := io.Copy(entry, bytes.NewReader(data)); err != nil {
			_ = writer.Close()
			_ = target.Close()
			return err
		}
	}
	if err := writer.Close(); err != nil {
		_ = target.Close()
		return err
	}
	return target.Close()
}

func readSigningKey(path string) (ed25519.PrivateKey, error) {
	keyPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("私钥必须是 PEM PKCS#8 格式")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	privateKey, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("私钥必须是 Ed25519")
	}
	return privateKey, nil
}

func main() {
	var output, binaryPath, uiDir, goos, goarch, requires, keyPath, keyID string
	flag.StringVar(&output, "out", "dist/intelligent-apikey.s2plugin", "输出插件包")
	flag.StringVar(&binaryPath, "binary", "", "插件二进制文件")
	flag.StringVar(&uiDir, "ui-dir", "examples/apikey-scheduler-plugin/ui", "插件 UI 目录")
	flag.StringVar(&goos, "goos", runtime.GOOS, "目标操作系统")
	flag.StringVar(&goarch, "goarch", runtime.GOARCH, "目标 CPU 架构")
	flag.StringVar(&requires, "requires", ">=0.1.179 <0.2.0", "宿主版本范围")
	flag.StringVar(&keyPath, "signing-key", "", "Ed25519 PKCS#8 PEM 私钥")
	flag.StringVar(&keyID, "key-id", "", "受信任发布者 ID")
	flag.Parse()
	if err := pack(output, binaryPath, uiDir, goos, goarch, requires, keyPath, keyID); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if keyPath != "" {
		privateKey, err := readSigningKey(keyPath)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = fmt.Fprintf(os.Stdout, "发布者公钥 Base64：%s\n", base64.StdEncoding.EncodeToString(privateKey.Public().(ed25519.PublicKey)))
	}
}

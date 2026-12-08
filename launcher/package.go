package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

func executableName() string {
	if runtime.GOOS == "windows" {
		return "鱼来.exe"
	}
	return "fishcome"
}

func assetSuffix() string {
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		return "windows"
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}

func packageName(release string) string {
	return "fishcome-" + release + "-" + assetSuffix() + ".zip"
}

var ruleLiteral = regexp.MustCompile("(?s)Object\\.freeze\\((\\{.*?\\})\\)")

func readRules(www string) (json.RawMessage, string, error) {
	text, err := os.ReadFile(filepath.Join(www, "rules.js"))
	if err != nil {
		return nil, "", err
	}
	match := ruleLiteral.FindSubmatch(text)
	if match == nil {
		return nil, "", errors.New("无法读取联机规则版本")
	}
	return parseRules(match[1])
}

func parseRules(raw []byte) (json.RawMessage, string, error) {
	invalid := errors.New("联机规则版本格式无效")
	if !json.Valid(raw) {
		return nil, "", invalid
	}
	reader := json.NewDecoder(bytes.NewReader(raw))
	reader.UseNumber()
	first, err := reader.Token()
	if err != nil || first != json.Delim('{') {
		return nil, "", invalid
	}
	var parts []string
	for reader.More() {
		if _, err := reader.Token(); err != nil {
			return nil, "", invalid
		}
		token, err := reader.Token()
		value, ok := token.(json.Number)
		if err != nil || !ok {
			return nil, "", invalid
		}
		number, err := value.Int64()
		if err != nil {
			return nil, "", invalid
		}
		parts = append(parts, strconv.FormatInt(number, 10))
	}
	if len(parts) == 0 {
		return nil, "", invalid
	}
	return json.RawMessage(raw), strings.Join(parts, "."), nil
}

type packageTemplate struct {
	version string
	exePath string
	exeSize int64
	exeMod  int64
	wwwKey  string
	reader  *zip.Reader
}

func (app *launcher) packageSourceState() (string, int64, int64, string, error) {
	var exePath string
	var err error
	if app.baseDir == app.root {
		exePath, err = os.Executable()
	} else {
		exePath, err = installedExecutable(app.root)
	}
	if err != nil {
		return "", 0, 0, "", err
	}
	exeInfo, err := os.Stat(exePath)
	if err != nil {
		return "", 0, 0, "", err
	}
	wwwRoot := filepath.Join(app.root, "www")
	var sig strings.Builder
	err = fs.WalkDir(os.DirFS(wwwRoot), ".", func(name string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() || !item.Type().IsRegular() {
			return err
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		sig.WriteString(name)
		sig.WriteByte(':')
		sig.WriteString(strconv.FormatInt(info.Size(), 10))
		sig.WriteByte(':')
		sig.WriteString(strconv.FormatInt(info.ModTime().UnixNano(), 10))
		sig.WriteByte('\n')
		return nil
	})
	if err != nil {
		return "", 0, 0, "", err
	}
	return exePath, exeInfo.Size(), exeInfo.ModTime().UnixNano(), sig.String(), nil
}

func (app *launcher) getPackageTemplate(ctx context.Context) (*packageTemplate, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		exePath, exeSize, exeMod, wwwKey, err := app.packageSourceState()
		if err != nil {
			return nil, err
		}
		app.pkgMu.Lock()
		if tmpl := app.pkgTemplate; tmpl != nil &&
			tmpl.version == version &&
			tmpl.exePath == exePath &&
			tmpl.exeSize == exeSize &&
			tmpl.exeMod == exeMod &&
			tmpl.wwwKey == wwwKey {
			app.pkgMu.Unlock()
			return tmpl, nil
		}
		if done := app.pkgBuildDone; done != nil {
			app.pkgMu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		app.pkgBuildDone = done
		app.pkgMu.Unlock()

		tmpl, err := app.buildPackageTemplate(exePath, exeSize, exeMod, wwwKey)
		app.pkgMu.Lock()
		if err == nil {
			app.pkgTemplate = tmpl
			app.pkgBuilds++
		}
		app.pkgBuildDone = nil
		close(done)
		app.pkgMu.Unlock()
		return tmpl, err
	}
}

func (app *launcher) buildPackageTemplate(exePath string, exeSize, exeMod int64, wwwKey string) (*packageTemplate, error) {
	if app.pkgBuildHook != nil {
		app.pkgBuildHook()
	}
	var data packageBuffer
	archive := zip.NewWriter(&data)
	header := func(name string, mode fs.FileMode) (io.Writer, error) {
		entry := &zip.FileHeader{Name: name, Method: zip.Deflate}
		entry.SetMode(mode)
		return archive.CreateHeader(entry)
	}
	copyBuf := make([]byte, 32*1024)
	writeFile := func(name, filename string, mode fs.FileMode) error {
		input, err := os.Open(filename)
		if err != nil {
			return err
		}
		defer input.Close()
		output, err := header(name, mode)
		if err != nil {
			return err
		}
		_, err = io.CopyBuffer(output, input, copyBuf)
		return err
	}

	exe := executableName()
	if err := writeFile(exe, exePath, 0755); err != nil {
		return nil, err
	}
	web := os.DirFS(filepath.Join(app.root, "www"))
	err := fs.WalkDir(web, ".", func(name string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() || !item.Type().IsRegular() {
			return err
		}
		return writeFile(path.Join("www", name), filepath.Join(app.root, "www", filepath.FromSlash(name)), 0644)
	})
	if err != nil {
		return nil, err
	}
	readme, err := header("使用说明.txt", 0644)
	if err != nil {
		return nil, err
	}
	instructions := "鱼来 " + version + "\r\n解压整个文件夹，运行 " + exe +
		"。\r\n浏览器进入固定本地地址 http://127.0.0.1:39241。" +
		"\r\n包内带有邀请码，启动后会尝试配对。也可在游戏中粘贴同事的邀请码。" +
		"\r\n关闭游戏页即退出世界，托盘菜单可退出启动器。" +
		"\r\n世界数据保存在浏览器，请按需导出身份和记忆备份。\r\n"
	if _, err := io.WriteString(readme, instructions); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(&data, data.size)
	if err != nil {
		return nil, err
	}
	tmpl := &packageTemplate{
		version: version,
		exePath: exePath,
		exeSize: exeSize,
		exeMod:  exeMod,
		wwwKey:  wwwKey,
		reader:  reader,
	}
	return tmpl, nil
}

func (app *launcher) writeDownloadPackageWithTemplate(w io.Writer, tmpl *packageTemplate, invite string) error {
	archive := zip.NewWriter(w)
	joinHeader := &zip.FileHeader{Name: "join.json", Method: zip.Store}
	joinHeader.SetMode(0600)
	join, err := archive.CreateHeader(joinHeader)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(join).Encode(map[string]string{"invite": invite}); err != nil {
		return err
	}
	for _, f := range tmpl.reader.File {
		if err := archive.Copy(f); err != nil {
			return err
		}
	}
	return archive.Close()
}

func (app *launcher) writeDownloadPackage(w io.Writer, invite string) error {
	tmpl, err := app.getPackageTemplate(context.Background())
	if err != nil {
		return err
	}
	return app.writeDownloadPackageWithTemplate(w, tmpl, invite)
}

func (app *launcher) downloadPackage(invite string) ([]byte, error) {
	var data bytes.Buffer
	if err := app.writeDownloadPackage(&data, invite); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// Keep the immutable ZIP template in fixed blocks. A single growing byte
// slice temporarily retained both the old and new executable-sized buffers;
// linking the simulation runtime made that peak exceed the download budget.
const packageBlockSize = 1 << 20

type packageBuffer struct {
	blocks [][]byte
	size   int64
}

func (b *packageBuffer) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		at := int(b.size % packageBlockSize)
		if at == 0 {
			b.blocks = append(b.blocks, make([]byte, packageBlockSize))
		}
		n := copy(b.blocks[len(b.blocks)-1][at:], p)
		b.size += int64(n)
		p = p[n:]
	}
	return total, nil
}
func (b *packageBuffer) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative package offset")
	}
	total := 0
	for len(p) > 0 && off < b.size {
		block, at := int(off/packageBlockSize), int(off%packageBlockSize)
		n := min(len(p), packageBlockSize-at, int(b.size-off))
		copy(p[:n], b.blocks[block][at:at+n])
		p = p[n:]
		off += int64(n)
		total += n
	}
	if len(p) > 0 {
		return total, io.EOF
	}
	return total, nil
}

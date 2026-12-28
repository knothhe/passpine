package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/knothhe/passpine/client/app"
	"github.com/knothhe/passpine/client/vault"
)

// key imports and exports key files byte for byte. pass has no such command,
// so any other argument still shows an entry or folder that is named "key".
func (c *command) key(args []string) error {
	if len(args) != 0 {
		switch args[0] {
		case "import":
			return c.importKey(args[1:])
		case "export":
			return c.exportKey(args[1:])
		}
	} else if entry, folder, err := c.lookup("key"); err != nil {
		return err
	} else if entry || len(folder) != 0 {
		return c.show([]string{"key"})
	}
	return c.usage("用法：%s key import [-f] 文件|- [条目名称]，或 %s key export [-f] 条目名称 文件|目录|-", c.program, c.program)
}

func (c *command) importKey(args []string) error {
	flags, positional, err := c.parseFlags(args, flagSpec{"f", "force", noValue})
	if err != nil {
		return err
	}
	_, force := flags["force"]
	if len(positional) < 1 || len(positional) > 2 {
		return c.usage("用法：%s key import [--force,-f] 文件|- [条目名称]", c.program)
	}
	source, target := positional[0], ""
	if len(positional) == 2 {
		target = positional[1]
	}
	stdin := source == "-"
	folder := target == "" || strings.HasSuffix(target, "/")
	if stdin && folder {
		return c.fail("从标准输入导入时，需要写出完整的条目名称。")
	}
	var data []byte
	if stdin {
		data, err = app.ReadKey(c.stdin)
	} else {
		data, err = app.ReadKeyFile(source)
	}
	if errors.Is(err, app.ErrKeyFileTooLarge) {
		return c.fail("文件超过 %d MiB 上限，未导入。", vault.MaxKeyFileSize>>20)
	}
	if err != nil {
		return c.fail("无法读取 %s，请检查文件和访问权限。", source)
	}
	defer clear(data)
	raw := string(data)
	name := cleanName(target)
	if folder {
		absolute, err := filepath.Abs(source)
		if err != nil {
			return err
		}
		name = path.Join(name, app.KeyEntryName(absolute, raw))
	}
	if err := vault.ValidatePath(name); err != nil {
		return err
	}
	info := vault.ClassifyKey(name, raw)
	if info == nil {
		if vault.ClassifyKey(name+".key", raw) != nil {
			return c.fail("单行密钥与密码无法区分，条目名称需要以 .key（私钥）或 .pub（公钥）结尾，例如 %s.key。", name)
		}
		return c.fail("未识别出密钥或证书内容，未导入。其他文本请使用 %s insert -m。", c.program)
	}
	// Scripts must opt in to replacing a key, even without a terminal.
	exists, err := c.exists(name)
	if err != nil {
		return err
	}
	if exists && !force {
		return c.fail("%s 已存在，未覆盖。使用 -f 可替换。", name)
	}
	if exists {
		err = c.write(name, raw)
	} else {
		var v vaultOperations
		if v, err = c.unlock(); err == nil {
			// An empty revision also rejects an entry created in the meantime.
			_, err = v.Save(name, raw, "")
		}
	}
	if err != nil {
		return err
	}
	c.commit(fmt.Sprintf("Import key file %s to store.", name))
	fmt.Fprintln(c.stderr, c.t("已导入 %s（%d 字节）。", name, info.Size))
	if info.Protection == vault.KeyUnprotected {
		fmt.Fprintln(c.stderr, c.t("提示：此私钥没有口令保护，导出的文件可被直接使用。"))
	}
	return nil
}

func (c *command) exportKey(args []string) error {
	flags, positional, err := c.parseFlags(args, flagSpec{"f", "force", noValue})
	if err != nil {
		return err
	}
	_, force := flags["force"]
	if len(positional) != 2 {
		return c.usage("用法：%s key export [--force,-f] 条目名称 文件|目录|-", c.program)
	}
	name, target := cleanName(positional[0]), positional[1]
	v, err := c.unlock()
	if err != nil {
		return err
	}
	doc, err := v.Read(name)
	if errors.Is(err, fs.ErrNotExist) {
		return c.fail("密码库中没有 %s。", name)
	}
	if err != nil {
		return err
	}
	if doc.Key == nil && vault.IsText(doc.Raw) {
		return c.fail("%s 不是密钥文件条目，请使用 %s show。", name, c.program)
	}
	data := []byte(doc.Raw)
	defer clear(data)
	if target == "-" {
		_, err = c.stdout.Write(data)
		return err
	}
	file, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = filepath.Join(file, path.Base(name))
	} else if strings.HasSuffix(filepath.ToSlash(target), "/") {
		return c.fail("目录 %s 不存在。", target)
	}
	err = app.WriteKeyFile(file, data, force)
	if errors.Is(err, app.ErrFileExists) {
		return c.fail("%s 已存在，未覆盖。使用 -f 可替换。", file)
	}
	if err != nil {
		return c.fail("无法写入 %s，请检查目录和访问权限。", file)
	}
	fmt.Fprintln(c.stderr, c.t("已导出到 %s。", file))
	return nil
}

// readContents reads piped entry contents and fails instead of truncating.
func (c *command) readContents(reader io.Reader) ([]byte, error) {
	contents, err := io.ReadAll(io.LimitReader(reader, vault.MaxEntrySize+1))
	if err == nil && len(contents) > vault.MaxEntrySize {
		err = vault.ErrTooLarge
	}
	if err != nil {
		clear(contents)
		return nil, err
	}
	return contents, nil
}

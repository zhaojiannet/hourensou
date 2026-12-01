package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/zhaojiannet/hourensou/internal/paths"
)

func cmdConfig(args []string) error {
	e, err := openEnv()
	if err != nil {
		return err
	}
	defer e.close()
	c := e.cfg
	if len(args) == 0 {
		b, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	switch {
	case args[0] == "port" && len(args) == 2:
		p, err := strconv.Atoi(args[1])
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("invalid port %q", args[1])
		}
		c.Port = p
	case args[0] == "exclude" && len(args) == 3 && (args[1] == "add" || args[1] == "remove"):
		root := projectArg(args[2])
		c.Exclude = slices.DeleteFunc(c.Exclude, func(s string) bool { return s == root })
		if args[1] == "add" {
			c.Exclude = append(c.Exclude, root)
		}
	case args[0] == "password" && len(args) == 2 && (args[1] == "on" || args[1] == "off"):
		c.NoPassword = args[1] == "off"
	case args[0] == "name" && len(args) == 3:
		root := projectArg(args[1])
		if c.Names == nil {
			c.Names = map[string]string{}
		}
		if args[2] == "" {
			delete(c.Names, root)
		} else {
			c.Names[root] = args[2]
		}
	default:
		return errUsage
	}
	if err := c.Save(e.dataDir); err != nil {
		return err
	}
	fmt.Println("saved")
	switch args[0] {
	case "port":
		fmt.Println("the page server moves to the new port within a minute")
	case "password":
		fmt.Println("the page server applies this within a minute")
	}
	return nil
}

// projectArg 把命令行给的目录换成项目根目录，跟记录任务时的算法一致。
func projectArg(dir string) string {
	if _, err := os.Stat(dir); err != nil {
		return paths.Clean(dir)
	}
	root, _ := paths.ProjectRoot(dir)
	return root
}

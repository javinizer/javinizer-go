// Command genicon writes the Windows resource file (icon and version details)
// that `go build` links into the .exe.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	var (
		icoPath = flag.String("ico", "", "path to the .ico file")
		outPath = flag.String("o", "", "output .syso path")
		arch    = flag.String("arch", "amd64", "target architecture: 386, amd64, arm64")
		ver     = flag.String("version", "0.0.0", "version shown in the file's properties")
	)
	flag.Parse()

	if *icoPath == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "usage: genicon -ico FILE.ico -o FILE.syso [-arch amd64] [-version 1.2.3]")
		os.Exit(2)
	}

	f, err := os.Open(*icoPath)
	exitOnError("open ico", err)
	defer func() { _ = f.Close() }()

	icon, err := winres.LoadICO(f)
	exitOnError("load ico", err)

	rs := &winres.ResourceSet{}
	exitOnError("set icon", rs.SetIcon(winres.RT_ICON, icon))

	info, err := versionInfo(*ver)
	exitOnError("version details", err)
	rs.SetVersionInfo(info)

	archs := map[string]winres.Arch{
		"386":   winres.ArchI386,
		"amd64": winres.ArchAMD64,
		"arm64": winres.ArchARM64,
	}
	targetArch, ok := archs[*arch]
	if !ok {
		fmt.Fprintf(os.Stderr, "genicon: unsupported arch %q (want 386, amd64, or arm64)\n", *arch)
		os.Exit(2)
	}

	out, err := os.Create(*outPath)
	exitOnError("create output", err)
	defer func() { _ = out.Close() }()

	exitOnError("write syso", rs.WriteObject(out, targetArch))
}

func versionInfo(ver string) (version.Info, error) {
	var info version.Info
	for _, field := range [][2]string{
		{version.ProductName, "Javinizer"},
		{version.FileDescription, "Javinizer"},
		{version.CompanyName, "Javinizer contributors"},
		{version.LegalCopyright, "Copyright (c) Javinizer contributors. MIT License."},
	} {
		if err := info.Set(version.LangDefault, field[0], field[1]); err != nil {
			return info, err
		}
	}
	ver = strings.TrimPrefix(ver, "v")
	info.SetProductVersion(ver)
	info.SetFileVersion(ver)
	return info, nil
}

func exitOnError(operation string, err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "genicon: %s: %v\n", operation, err)
		os.Exit(1)
	}
}

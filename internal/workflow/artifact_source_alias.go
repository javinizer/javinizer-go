package workflow

import "github.com/spf13/afero"

func artifactSameRegularFile(fs afero.Fs, source, target string) bool {
	lst, ok := fs.(afero.Lstater)
	if !ok {
		return false
	}
	info, noFollow, err := lst.LstatIfPossible(source)
	if err != nil || !noFollow {
		return false
	}
	identity := captureArtifactSourceIdentity(fs, source, info)
	if !identity.hasDevIno {
		return false
	}
	info, noFollow, err = lst.LstatIfPossible(target)
	if err != nil || !noFollow || !identity.matches(fs, target, info) {
		return false
	}
	info, noFollow, err = lst.LstatIfPossible(source)
	return err == nil && noFollow && identity.matches(fs, source, info)
}

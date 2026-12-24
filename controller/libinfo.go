package controller

import (
	"strings"
	"os"
	"errors"
	"path/filepath"
	"fmt"
	"archive/zip"
	"hash/crc32"
	"io"
	"golang.org/x/exp/slices"
)

type LibraryInfo struct {
	LibName string
	LibPath string
	RealFilePath string
	NonElfOffset uint64
	Process *Process
	SymbolExtracted bool
}

func CreateLibrary(process *Process, libName string) (*LibraryInfo, error) {
	libInfo := &LibraryInfo{}
	libInfo.LibName = libName
	libInfo.Process = process
	libInfo.SymbolExtracted = false
	if err := libInfo.ParseLibrary(); err != nil {
		return &LibraryInfo{}, err
	}
	return libInfo, nil
}

func (this *LibraryInfo) ParseLibrary() error {
	if this.LibName == "" {
		return fmt.Errorf("ParseLibrary: No Library Name Specified.")
	}
	if this.LibPath != "" {
		if _, err := os.Stat(this.LibPath); err != nil {
            return err
        }
		this.RealFilePath = this.LibPath
		return nil
	}
	if strings.HasPrefix(this.LibName, "/") {
        if _, err := os.Stat(this.LibName); err != nil {
            return err
        }
        this.LibPath = this.LibName
		this.RealFilePath = this.LibName
	} else {
		err := this.LocateLibrary()
		if err != nil {
			return err
		}
	}
	return nil
	// fmt.Printf("Found library at %s\n", libInfo.RealFilePath)
}

func (this *LibraryInfo) LocateLibrary() error {
	if this.Process == nil {
		return errors.New("LocateLibrary: process info not found")
	}
	SearchPath := this.Process.GetLibSearchPaths()
	
	var full_paths []string
    for _, paths := range SearchPath {
        check_path := strings.TrimRight(paths, "/") + "/" + this.LibName
        _, err := os.Stat(check_path)
        if err != nil {
            continue
        }
        path_info, err := os.Lstat(check_path)
        if err != nil {
            continue
        }
        if path_info.Mode()&os.ModeSymlink != 0 {
            real_path, err := filepath.EvalSymlinks(check_path)
            if err != nil {
                continue
            }
            check_path = real_path
        }
        if !slices.Contains(full_paths, check_path) {
            full_paths = append(full_paths, check_path)
        }
    }

    if len(full_paths) == 0 {
		// 在 apk 里找
		lib_search_paths := []string{"lib/arm64-v8a"}
    	for _, apk_path := range SearchPath {
        	if !strings.HasSuffix(apk_path, ".apk") {
           		continue
        	}
			zf, err := zip.OpenReader(apk_path)
			if err != nil {
				return err
			}

			for _, f := range zf.File {
				for _, search_path := range lib_search_paths {
					check_path := search_path + "/" + this.LibName
					if f.Name == check_path {
						this.RealFilePath = apk_path
						if this.LibPath, err = this.Process.extractLibrary(f, this.LibName); err != nil {
							return err
						}
						offset, err := f.DataOffset()
						if err != nil {
							return err
						}
						this.NonElfOffset = uint64(offset)
						return nil
					}
                }
            }
        }
		return errors.New(fmt.Sprintf("LocateLibrary: can not find %s in any apk", this.LibName))
    }
    // 在已有的搜索路径下可能存在多个同名的库 提示用户指定全路径
    if len(full_paths) > 1 {
        return fmt.Errorf("LocateLibrary: find %d libs with the same name\n%s", len(full_paths), strings.Join(full_paths[:], "\n\t"))
    }
    // 修正为完整路径
    this.LibPath = full_paths[0]
	this.RealFilePath = this.LibPath
	return nil
}

// extractLibrary copies a library out of an APK, so that it can be parsed, and returns
// the path of the copy. The directory is eDBG's own: next to the executable, a file of
// the same name could belong to someone else. A copy from another version of the app is
// replaced.
func (this *Process) extractLibrary(f *zip.File, name string) (string, error) {
	path := filepath.Join(this.ExecPath, "edbg-libs", this.PackageName, name)
	if data, err := os.ReadFile(path); err == nil && crc32.ChecksumIEEE(data) == f.CRC32 {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	src, err := f.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(dst, src)
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	return path, err
}

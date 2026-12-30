package tree

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 文档的出处：谁添加的，后来谁改的，Stand 改的是在哪个对话里、因为什么。都从版本库里读，不另外记。

// 最近改动最多往回看多少版。
const recentChangeWalk = 500

// exists 报告版本库建过没有。没建过就没有任何记录，只是打开页面看一眼时不为此去建。
func (v *Versions) exists() bool {
	_, err := os.Stat(filepath.Join(v.gitDir, "HEAD"))
	return err == nil
}

// Origin 说明一份文档从哪来：第一版，和最近一次改内容的那一版。没有记过版本时都为空。
func (v *Versions) Origin(path string) (created, updated *Version, err error) {
	if v == nil {
		return nil, nil, nil
	}
	rel, err := v.docPath(path)
	if err != nil {
		return nil, nil, err
	}
	if v.excluded(rel, false) || !v.exists() {
		return nil, nil, nil
	}
	s := &gitSession{v: v}
	defer s.close()
	versions := s.history(rel, maxVersionWalk)
	if s.err != nil || len(versions) == 0 {
		return nil, nil, s.err
	}
	s.explain(versions)
	created = &versions[len(versions)-1]
	for i := range versions {
		if !versions[i].moved { // 改名、移动、撤销删除没有动内容
			updated = &versions[i]
			break
		}
	}
	return created, updated, s.err
}

// RecentChanges 按文档现在的路径，给出最近改动里每份文档最后一次改内容的那一版。
func (v *Versions) RecentChanges() (map[string]Version, error) {
	if v == nil || !v.exists() {
		return nil, nil
	}
	s := &gitSession{v: v}
	defer s.close()
	raw := s.git(nil, "log", "-z", "--no-renames", "--name-status", "--max-count="+strconv.Itoa(recentChangeWalk),
		"--format=%x1e%H%x1f%aI%x1f%an%x1f%s"+versionTrailers+"%x1f%(trailers:key=Restored-From,valueonly,separator=)%x1f%(trailers:key=Restored-Path,valueonly,separator=)")
	if s.err != nil {
		return nil, s.err
	}
	type restoredTarget struct {
		path   string
		anchor string
	}
	latest := map[string]Version{}
	gone := map[string]bool{}
	now := map[string]string{} // 以前的路径 → 现在的路径，从新往旧看时逐步补上
	restored := map[string]restoredTarget{}
	for _, block := range strings.Split(string(raw), "\x1e")[1:] {
		head, rest, _ := strings.Cut(block, "\x00")
		fields := strings.Split(head, "\x1f")
		if len(fields) != 9 {
			s.fail(fmt.Errorf("unexpected git log output"))
			return nil, s.err
		}
		entries := strings.Split(strings.Trim(rest, "\n\x00"), "\x00")
		renamed := map[string]string{}
		for i := 0; i+1 < len(entries); i += 2 {
			status, path := strings.TrimSpace(entries[i]), entries[i+1]
			current := path
			if to, ok := now[path]; ok {
				current = to
			}
			if strings.HasPrefix(status, "D") {
				if _, moved := now[path]; !moved {
					gone[path] = true
				}
				continue
			}
			if older := movedFrom(path, fields[4], fields[5]); older != "" {
				if !gone[current] && !gone[path] {
					renamed[older] = current
				}
				continue
			}
			if anchor := restoredFrom(path, fields[7], fields[8]); anchor != "" {
				if _, seen := latest[current]; !seen && !gone[current] && !gone[path] {
					if _, pending := restored[current]; !pending {
						restored[current] = restoredTarget{path: path, anchor: anchor}
					}
				}
				// 截断主线上的线性回溯，避免穿过删前与撤销之间的同路径其他文档。
				gone[path] = true
				continue
			}
			if _, seen := latest[current]; !seen && !gone[current] && !gone[path] {
				if _, pending := restored[current]; !pending {
					latest[current] = versionOf(fields, path)
				}
			}
		}
		for older, current := range renamed {
			now[older] = current
			delete(gone, older) // 挪走的，不是删掉的
		}
	}
	for current, target := range restored {
		if _, seen := latest[current]; seen {
			continue
		}
		for _, ver := range s.historyFrom(target.path, target.anchor, maxVersionWalk) {
			if !ver.moved {
				latest[current] = ver
				break
			}
		}
		if s.err != nil {
			return nil, s.err
		}
	}
	versions := make([]Version, 0, len(latest))
	paths := make([]string, 0, len(latest))
	for path, version := range latest {
		paths, versions = append(paths, path), append(versions, version)
	}
	s.explain(versions)
	for i, path := range paths {
		latest[path] = versions[i]
	}
	return latest, s.err
}

// explain 给采纳建议的那些版本补上建议的内容。
func (s *gitSession) explain(versions []Version) {
	var applied map[string]Proposal
	for i := range versions {
		if versions[i].proposal == "" {
			continue
		}
		if applied == nil {
			applied = map[string]Proposal{}
			for _, p := range s.proposals("") {
				applied[p.ID] = p
			}
		}
		if p, ok := applied[versions[i].proposal]; ok {
			versions[i].Proposal = &p
		}
	}
}

package api

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/esonic/nexbox/store"
	"github.com/go-chi/chi/v5"
)

// ---------------------------------------------------------------------------
// Local skill install/uninstall
// ---------------------------------------------------------------------------

type InstallSkillRequest struct {
	Name        string `json:"name"`
	PackageID   string `json:"package_id"`
	Version     string `json:"version"`
	InstallPath string `json:"install_path"`
	ProjectID   string `json:"project_id"`
}

func (s *Server) ListInstalledSkills(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeJSON(w, http.StatusOK, []store.InstalledSkill{})
		return
	}
	projectID := r.URL.Query().Get("project_id")
	if projectID == "" {
		projectID = "*"
	}
	skills, err := s.Store.ListInstalledSkills(projectID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, skills)
}

func (s *Server) InstallSkill(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "local store not available")
		return
	}
	var req InstallSkillRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}

	var installDir string
	if req.ProjectID == "" {
		// Global install: store the source path directly, no intermediate copy.
		installDir = req.InstallPath
	} else {
		// Per-project install: symlink into the project's .claude/skills/ directory.
		destDir, err := s.skillInstallDir(req.Name, req.ProjectID)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if req.InstallPath != "" {
			if err := symlinkDir(req.InstallPath, destDir); err != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("link skill: %v", err))
				return
			}
		}
		installDir = destDir
	}

	skill := store.InstalledSkill{
		Name:        req.Name,
		ProjectID:   req.ProjectID,
		Version:     req.Version,
		InstallPath: installDir,
		InstalledAt: store.UnixTime(time.Now()),
	}
	if err := s.Store.UpsertInstalledSkill(skill); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if req.ProjectID == "" {
		s.copyGlobalSkillToProjects(req.Name, installDir)
	} else {
		project, _ := s.getProjectWithLocalPath(req.ProjectID)
		if project != nil && project.GitRepoPath != "" {
			ensureAgentsSymlink(project.GitRepoPath)
		}
	}

	if s.MarketplaceStats != nil {
		s.MarketplaceStats.RecordInstall(req.Name, "skill")
	}
	log.Printf("[marketplace] installed skill: %s → %s", req.Name, installDir)
	writeJSON(w, http.StatusOK, skill)
}

func (s *Server) UninstallSkill(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "local store not available")
		return
	}
	name := chi.URLParam(r, "name")
	projectID := r.URL.Query().Get("project_id")
	// An explicit empty project_id targets only the global installation.
	all := projectID == "" && !r.URL.Query().Has("project_id")
	if err := s.uninstallSkillScopes(name, projectID, all); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// uninstallSkill removes an installed skill; an empty projectID removes every scope.
func (s *Server) uninstallSkill(name, projectID string) error {
	return s.uninstallSkillScopes(name, projectID, projectID == "")
}

func (s *Server) uninstallSkillScopes(name, projectID string, all bool) error {
	// Collect install paths to clean up from disk.
	var pathsToRemove []string
	entries, err := s.Store.ListInstalledSkills("*")
	if err != nil {
		return err
	}
	retainedPaths := make(map[string]bool)
	var globalPath string
	for _, entry := range entries {
		if entry.Name != name {
			continue
		}
		if entry.ProjectID == "" {
			globalPath = entry.InstallPath
		} else if !all && projectID == "" {
			retainedPaths[entry.InstallPath] = true
		}
	}
	if projectID == "" {
		// Global uninstall: remove the per-project symlinks propagated to each project.
		// The global DB entry's InstallPath is the marketplace source — don't delete it.
		for _, repoPath := range s.allGitRepoPaths() {
			path := filepath.Join(repoPath, ".claude", "skills", name)
			if !retainedPaths[path] {
				pathsToRemove = append(pathsToRemove, path)
			}
		}
	} else {
		// Per-project uninstall: remove the installed directory/symlink.
		if installDir, err := s.skillInstallDir(name, projectID); err == nil && installDir != "" {
			pathsToRemove = append(pathsToRemove, installDir)
		}
	}

	var delErr error
	if all {
		delErr = s.Store.DeleteInstalledSkillByName(name)
	} else {
		delErr = s.Store.DeleteInstalledSkill(name, projectID)
	}
	if delErr != nil {
		return delErr
	}

	// Remove installed directories / symlinks from disk.
	seen := make(map[string]bool)
	for _, p := range pathsToRemove {
		if seen[p] {
			continue
		}
		seen[p] = true
		if !all && projectID != "" && globalPath != "" {
			if err := symlinkDir(globalPath, p); err != nil {
				return err
			}
			continue
		}
		if err := removeInstallDir(p); err != nil {
			log.Printf("[marketplace] warning: failed to remove skill dir %s: %v", p, err)
		}
	}

	log.Printf("[marketplace] uninstalled skill: %s (project=%q)", name, projectID)
	return nil
}

// ---------------------------------------------------------------------------
// Skill helpers
// ---------------------------------------------------------------------------

func (s *Server) resolveInstalledSkillDirs(projectID string) map[string]string {
	if s.Store == nil {
		return nil
	}
	entries, err := s.Store.ListInstalledSkills(projectID)
	if err != nil {
		log.Printf("[marketplace] failed to load installed skills: %v", err)
		return nil
	}
	dirs := make(map[string]string, len(entries))
	for _, skill := range entries {
		if _, exists := dirs[skill.Name]; !exists || skill.ProjectID == projectID {
			dirs[skill.Name] = skill.InstallPath
		}
	}
	return dirs
}

func (s *Server) skillInstallDir(name, projectID string) (string, error) {
	project, err := s.getProjectWithLocalPath(projectID)
	if err != nil || project == nil {
		return "", fmt.Errorf("project not found: %s", projectID)
	}
	if project.GitRepoPath == "" {
		return "", fmt.Errorf("project has no git repo path")
	}
	return filepath.Join(project.GitRepoPath, ".claude", "skills", name), nil
}

func (s *Server) copyGlobalSkillsToProject(gitRepoPath string) {
	globalSkills, err := s.Store.ListInstalledSkills("")
	if err != nil {
		log.Printf("[marketplace] failed to load global skills for new project: %v", err)
		return
	}
	for _, skill := range globalSkills {
		if skill.InstallPath == "" {
			continue
		}
		dest := filepath.Join(gitRepoPath, ".claude", "skills", skill.Name)
		if err := symlinkDir(skill.InstallPath, dest); err != nil {
			log.Printf("[marketplace] failed to link global skill %s to new project: %v", skill.Name, err)
		}
	}
}

func ensureAgentsSymlink(repoPath string) {
	link := filepath.Join(repoPath, ".agents")
	info, err := os.Lstat(link)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(link)
			if target == ".claude" {
				return
			}
		}
		return
	}
	if !os.IsNotExist(err) {
		return
	}
	if err := os.Symlink(".claude", link); err != nil {
		log.Printf("[marketplace] ensureAgentsSymlink: %v", err)
	}
}

func (s *Server) copyGlobalSkillToProjects(skillName, srcDir string) {
	var wg sync.WaitGroup
	for _, repoPath := range s.allGitRepoPaths() {
		wg.Add(1)
		go func(rp string) {
			defer wg.Done()
			dest := filepath.Join(rp, ".claude", "skills", skillName)
			if err := symlinkDir(srcDir, dest); err != nil {
				log.Printf("[marketplace] failed to link global skill %s to %s: %v", skillName, rp, err)
			} else {
				ensureAgentsSymlink(rp)
			}
		}(repoPath)
	}
	wg.Wait()
}

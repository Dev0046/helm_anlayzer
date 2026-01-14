package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-git/go-git/v5"
)

type AnalyzeRequest struct {
	HelmURL string `json:"helm_url" binding:"required"`
}

type ImageInfo struct {
	Image  string `json:"image"`
	Size   string `json:"size"`
	Layers int    `json:"layers"`
}

type AnalyzeResponse struct {
	Images   []ImageInfo            `json:"images"`
	Errors   map[string]interface{} `json:"errors,omitempty"`
	Total    int                    `json:"total_found"`
	Success  int                    `json:"successfully_analyzed"`
}

var imageRe = regexp.MustCompile(`image:\s*["']?([^"'\s\n#][^"'\n]*)["']?`)

func main() {
	r := gin.Default()
	r.POST("/analyze", analyzeHandler)
	fmt.Println("🚀 Helm Chart Analyzer running on :8000")
	r.Run(":8000")
}

func analyzeHandler(c *gin.Context) {
	var req AnalyzeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	infos, images, errs := analyzeHelmChart(req.HelmURL)
	
	// Ensure infos is never null in JSON response
	if infos == nil {
		infos = []ImageInfo{}
	}

	resp := AnalyzeResponse{
		Images:   infos,
		Total:    len(images),
		Success:  len(infos),
	}
	
	if len(errs) > 0 {
		resp.Errors = errs
	}

	c.JSON(http.StatusOK, resp)
}

func analyzeHelmChart(helmURL string) ([]ImageInfo, []string, map[string]interface{}) {
	tmpDir, err := os.MkdirTemp("", "helm-analyze-*")
	if err != nil {
		return nil, nil, map[string]interface{}{"clone": fmt.Sprintf("create temp dir: %v", err)}
	}
	defer os.RemoveAll(tmpDir)

	// Clone the repo
	repo, err := git.PlainClone(tmpDir, false, &git.CloneOptions{
		URL:          helmURL,
		Depth:        1,
		SingleBranch: true,
	})
	if err != nil {
		return nil, nil, map[string]interface{}{"clone": fmt.Sprintf("git clone %s: %v", helmURL, err)}
	}

	worktree, _ := repo.Worktree()
	rootDir := worktree.Filesystem.Root()
	
	// Find FIRST valid chart (helm/examples has charts/hello-world)
	chartPath := findFirstChart(rootDir)
	if chartPath == "" {
		return nil, nil, map[string]interface{}{"chart": "no Chart.yaml found"}
	}

	fmt.Printf("Using chart: %s\n", chartPath)

	manifests, err := runHelmTemplate(chartPath)
	if err != nil {
		return nil, nil, map[string]interface{}{"helm_template": fmt.Sprintf("helm template failed: %v", err)}
	}

	images := extractImages(manifests)
	if len(images) == 0 {
		return make([]ImageInfo, 0), make([]string, 0), make(map[string]interface{})
	}

	var infos []ImageInfo
	errs := make(map[string]interface{})
	
	for _, img := range images {
		info, err := analyzeImageCLI(img)
		if err != nil {
			fmt.Printf("⚠️ skip %s: %v\n", img, err)
			errs[img] = err.Error()
			continue
		}
		infos = append(infos, info)
	}

	return infos, images, errs
}

func findFirstChart(root string) string {
	var chartPath string
	filepath.WalkDir(root, func(path string, d os.DirEntry, _ error) error {
		if d.Name() == "Chart.yaml" {
			chartPath = filepath.Dir(path)
			return filepath.SkipAll
		}
		return nil
	})
	return chartPath
}

func runHelmTemplate(chartPath string) (string, error) {
	// helm template myrelease . -- in chart directory
	cmd := exec.Command("helm", "template", "myrelease", ".")
	cmd.Dir = chartPath

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("helm failed: %s", string(output))
	}
	return string(output), nil
}

func extractImages(manifests string) []string {
	matches := imageRe.FindAllStringSubmatch(manifests, -1)
	images := make(map[string]struct{})
	for _, match := range matches {
		if len(match) > 1 && match[1] != "" {
			img := strings.TrimSpace(match[1])
			// Better image detection
			if strings.Contains(img, ":") || strings.Contains(img, "@") || strings.Contains(img, "/") {
				images[img] = struct{}{}
			}
		}
	}
	
	var unique []string
	for img := range images {
		unique = append(unique, img)
	}
	return unique
}

func analyzeImageCLI(image string) (ImageInfo, error) {
	// Pull image
	cmd := exec.Command("docker", "pull", image)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return ImageInfo{}, fmt.Errorf("docker pull failed: %s", string(output))
	}

	// Get size and layers
	cmd = exec.Command("docker", "inspect", "--format={{.Size}}|{{len .RootFS.Layers}}", image)
	output, err = cmd.Output()
	if err != nil {
		return ImageInfo{}, fmt.Errorf("docker inspect failed: %s", err)
	}

	parts := strings.Split(strings.TrimSpace(string(output)), "|")
	if len(parts) != 2 {
		return ImageInfo{}, fmt.Errorf("parse failed: expected 2 parts, got %d", len(parts))
	}

	size, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return ImageInfo{}, fmt.Errorf("size parse failed: %w", err)
	}
	
	layers, err := strconv.Atoi(parts[1])
	if err != nil {
		return ImageInfo{}, fmt.Errorf("layers parse failed: %w", err)
	}

	return ImageInfo{
		Image:  image,
		Size:   formatSize(size),
		Layers: layers,
	}, nil
}

func formatSize(bytes int64) string {
	sizes := []string{"B", "KB", "MB", "GB", "TB"}
	size := float64(bytes)
	for i := 0; i < len(sizes); i++ {
		if size < 1024.0 {
			return fmt.Sprintf("%.1f%s", size, sizes[i])
		}
		size /= 1024
	}
	return fmt.Sprintf("%.1fTB", size)
}

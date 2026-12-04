package api

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"clouddesktop/server/internal/auth"
	"clouddesktop/server/internal/store"
)

type Server struct {
	store store.Store
}

func NewRouter(st store.Store) *gin.Engine {
	gin.SetMode(gin.TestMode)
	server := &Server{store: st}
	router := gin.New()
	router.Use(gin.Recovery())
	router.Use(corsMiddleware())

	api := router.Group("/api")
	api.GET("/health", server.health)
	api.POST("/auth/login", server.login)
	api.GET("/dashboard", server.dashboard)

	api.GET("/terminals", server.listTerminals)
	api.GET("/terminals/:id", server.getTerminal)
	api.POST("/terminals/commands", server.createTerminalCommands)
	api.POST("/terminals/:id/commands", server.createTerminalCommand)

	api.GET("/images", server.listImages)
	api.POST("/images", server.createImage)
	api.POST("/images/:id/publish", server.publishImage)
	api.GET("/image-versions", server.listImageVersions)

	api.GET("/snapshots", server.listSnapshots)
	api.POST("/snapshots", server.createSnapshot)
	api.GET("/snapshots/:id", server.getSnapshot)
	api.POST("/snapshots/:id/publish", server.publishSnapshot)
	api.POST("/snapshots/:id/restore", server.restoreSnapshot)
	api.POST("/snapshots/:id/archive", server.archiveSnapshot)

	api.GET("/system-templates", server.listSystemTemplates)
	api.POST("/system-templates", server.createSystemTemplate)
	api.POST("/system-templates/:id/apply", server.applySystemTemplate)

	api.GET("/tasks", server.listTasks)
	api.POST("/tasks/:id/cancel", server.cancelTask)

	api.GET("/settings", server.getSettings)
	api.PUT("/settings", server.updateSettings)

	agent := api.Group("/agent")
	agent.POST("/register", server.agentRegister)
	agent.POST("/heartbeat", server.agentHeartbeat)
	agent.GET("/tasks", server.agentTasks)
	agent.POST("/tasks/:id/progress", server.agentTaskProgress)
	agent.GET("/images/:version_id/download", server.agentImageDownload)
	agent.POST("/uploads/init", server.uploadInit)
	agent.PUT("/uploads/:upload_id/chunks/:index", server.uploadChunk)
	agent.POST("/uploads/:upload_id/complete", server.uploadComplete)

	return router
}

func (s *Server) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (s *Server) login(c *gin.Context) {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	admin, ok := s.store.FindAdminByUsername(input.Username)
	if !ok || !auth.CheckPassword(admin.PasswordHash, input.Password) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid username or password"})
		return
	}
	token, err := auth.IssueAdminToken(admin.ID, admin.Username)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue token"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": token, "username": admin.Username})
}

func (s *Server) dashboard(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.Dashboard())
}

func (s *Server) listTerminals(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListTerminals())
}

func (s *Server) getTerminal(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	terminal, ok := s.store.GetTerminal(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "terminal not found"})
		return
	}
	c.JSON(http.StatusOK, terminal)
}

func (s *Server) createTerminalCommand(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var input struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	taskID, err := s.store.CreateTask(input.Type, []int64{id}, input.Payload)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"task_id": taskID, "target_count": 1})
}

func (s *Server) createTerminalCommands(c *gin.Context) {
	var input struct {
		TerminalIDs []int64        `json:"terminal_ids"`
		Type        string         `json:"type"`
		Payload     map[string]any `json:"payload"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	taskID, err := s.store.CreateTask(input.Type, input.TerminalIDs, input.Payload)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"task_id": taskID, "target_count": len(input.TerminalIDs)})
}

func (s *Server) listImages(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListImages())
}

func (s *Server) createImage(c *gin.Context) {
	var input store.CreateImageInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	image, err := s.store.CreateImage(input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, image)
}

func (s *Server) publishImage(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	image, err := s.store.PublishImage(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, image)
}

func (s *Server) listImageVersions(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListImageVersions())
}

func (s *Server) listSnapshots(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListSnapshots())
}

func (s *Server) createSnapshot(c *gin.Context) {
	var input store.CreateSnapshotInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	snapshot, err := s.store.CreateSnapshot(input)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "parent") {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, snapshot)
}

func (s *Server) getSnapshot(c *gin.Context) {
	id, err := parsePathID(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid snapshot id"})
		return
	}
	snapshot, ok := s.store.GetSnapshot(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "snapshot not found"})
		return
	}
	c.JSON(http.StatusOK, snapshot)
}

func (s *Server) publishSnapshot(c *gin.Context) {
	id, err := parsePathID(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid snapshot id"})
		return
	}
	snapshot, err := s.store.PublishSnapshot(id)
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, snapshot)
}

func (s *Server) restoreSnapshot(c *gin.Context) {
	id, err := parsePathID(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid snapshot id"})
		return
	}
	var input struct {
		TerminalIDs             []int64 `json:"terminal_ids"`
		TargetDisk              string  `json:"target_disk"`
		DestructiveAcknowledged bool    `json:"destructive_acknowledged"`
		ConfirmDestructive      bool    `json:"confirm_destructive"`
		MaterializationMode     string  `json:"materialization_mode"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	acknowledged := input.DestructiveAcknowledged || input.ConfirmDestructive
	if input.MaterializationMode != "" && input.MaterializationMode != "disk" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "materialization_mode must be disk"})
		return
	}
	taskID, err := s.store.RestoreSnapshot(id, input.TerminalIDs, input.TargetDisk, acknowledged)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "snapshot") && !strings.Contains(err.Error(), "acknowledgement") {
			status = http.StatusConflict
		}
		if strings.Contains(err.Error(), "not found") && strings.Contains(err.Error(), "snapshot") {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"task_id": taskID, "snapshot_id": id, "target_count": len(input.TerminalIDs)})
}

func (s *Server) archiveSnapshot(c *gin.Context) {
	id, err := parsePathID(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid snapshot id"})
		return
	}
	snapshot, err := s.store.ArchiveSnapshot(id)
	if err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, snapshot)
}

func parsePathID(c *gin.Context) (int64, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid id")
	}
	return id, nil
}

func (s *Server) listSystemTemplates(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListSystemTemplates())
}

func (s *Server) createSystemTemplate(c *gin.Context) {
	var input store.CreateSystemTemplateInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	template, err := s.store.CreateSystemTemplate(input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, template)
}

func (s *Server) applySystemTemplate(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var input struct {
		TerminalIDs []int64 `json:"terminal_ids"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	template, ok := s.store.GetSystemTemplate(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "system template not found"})
		return
	}
	taskID, err := s.store.CreateTask("apply_system_template", input.TerminalIDs, map[string]any{
		"system_template_id": template.ID,
		"image_version_id":   template.ImageVersionID,
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"task_id": taskID})
}

func (s *Server) listTasks(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.ListTasks())
}

func (s *Server) cancelTask(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "cancel_requested"})
}

func (s *Server) getSettings(c *gin.Context) {
	c.JSON(http.StatusOK, s.store.Settings())
}

func (s *Server) updateSettings(c *gin.Context) {
	var input map[string]string
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	s.store.UpdateSettings(input)
	c.JSON(http.StatusOK, s.store.Settings())
}

func (s *Server) agentRegister(c *gin.Context) {
	var input store.RegisterTerminalInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	terminal, err := s.store.RegisterTerminal(input)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"terminal_id":    terminal.ID,
		"terminal_token": terminal.Token,
	})
}

func (s *Server) agentHeartbeat(c *gin.Context) {
	token := bearerToken(c)
	var input store.HeartbeatInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	terminal, err := s.store.UpdateHeartbeat(token, input)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, terminal)
}

func (s *Server) agentTasks(c *gin.Context) {
	tasks, err := s.store.ListTasksForToken(bearerToken(c))
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	response := make([]gin.H, 0, len(tasks))
	for _, task := range tasks {
		response = append(response, gin.H{
			"id":           task.TaskID,
			"target_id":    task.ID,
			"type":         task.Type,
			"status":       task.Status,
			"progress":     task.Progress,
			"stage":        task.Stage,
			"payload_json": task.PayloadJSON,
		})
	}
	c.JSON(http.StatusOK, response)
}

func (s *Server) agentTaskProgress(c *gin.Context) {
	taskID, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var input store.TaskProgressInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	if err := s.store.UpdateTaskProgress(bearerToken(c), taskID, input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (s *Server) agentImageDownload(c *gin.Context) {
	versionID, _ := strconv.ParseInt(c.Param("version_id"), 10, 64)
	version, ok := s.store.GetImageVersion(versionID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "image version not found"})
		return
	}
	file, err := os.Open(version.FilePath)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "image file not found"})
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to stat image file"})
		return
	}
	c.Header("Accept-Ranges", "bytes")
	c.Header("X-Image-SHA256", version.SHA256)
	http.ServeContent(c.Writer, c.Request, stat.Name(), stat.ModTime(), file)
}

func (s *Server) uploadInit(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"upload_id": "dev-upload"})
}

func (s *Server) uploadChunk(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "chunk_received"})
}

func (s *Server) uploadComplete(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "upload_complete"})
}

func bearerToken(c *gin.Context) string {
	header := c.GetHeader("Authorization")
	return strings.TrimPrefix(header, "Bearer ")
}

func corsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Authorization,Content-Type,Range")
			c.Header("Access-Control-Expose-Headers", "Accept-Ranges,Content-Length,Content-Range,X-Image-SHA256")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

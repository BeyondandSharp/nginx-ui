package external_notify

import (
	"context"
	"errors"
	"net/http"
	"time"

	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

const externalNotifyTestTimeout = 10 * time.Second

func InitRouter(r *gin.RouterGroup) {
	c := cosy.Api[model.ExternalNotify]("/external_notifies")
	mutationMiddleware := []gin.HandlerFunc{
		middleware.RequireInteractiveUser(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
	}

	// Reads remain available to authenticated API clients, while changing a
	// notifier requires an interactive administrator because its configuration
	// controls an outbound request destination.
	c.BeforeCreate(mutationMiddleware...).
		BeforeModify(mutationMiddleware...).
		BeforeDestroy(mutationMiddleware...).
		BeforeRecover(mutationMiddleware...)
	c.WithoutGet().WithoutGetList().WithoutDestroy().WithoutCreate().WithoutModify()
	c.InitRouter(r)

	// Reads come from the storage provider; mutations keep the cosy CRUD for
	// now because channels are updated with the current API shape.
	r.GET("external_notifies", listChannels)
	r.GET("external_notifies/:id", getChannel)
	r.POST("external_notifies", append(mutationMiddleware, createChannel)...)
	r.POST("external_notifies/:id", append(mutationMiddleware, modifyChannel)...)
	r.DELETE(
		"external_notifies/:id",
		middleware.RequireInteractiveUser(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
		destroyChannel,
	)

	// Sending a test message posts to whatever endpoint the caller supplies.
	r.POST(
		"/external_notifies/test",
		middleware.RequireInteractiveUser(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
		testMessage,
	)
}

// redactConfigForReadOnlyTokens hides notifier configuration values from
// service tokens without api:write. Which keys are secret depends on the
// notifier type (bot tokens, SMTP passwords, webhook URLs that embed a key), so
// every value is redacted while the keys and the other fields stay readable.
func redactConfigForReadOnlyTokens(ctx *cosy.Ctx[model.ExternalNotify]) {
	if !internalmcp.IsReadOnlyServiceTokenRequest(ctx.Context) {
		return
	}
	ctx.SetTransformer(func(notifier *model.ExternalNotify) model.ExternalNotify {
		redacted := *notifier
		redacted.Config = internalmcp.RedactValues(notifier.Config)
		return redacted
	})
}

// testMessage sends a test message with direct parameters
func testMessage(c *gin.Context) {
	var req struct {
		Type     string            `json:"type" binding:"required"`
		Language string            `json:"language" binding:"required"`
		Config   map[string]string `json:"config" binding:"required"`
	}
	if !cosy.BindAndValid(c, &req) {
		return
	}

	// Send test notification with direct parameters
	ctx, cancel := context.WithTimeout(c.Request.Context(), externalNotifyTestTimeout)
	defer cancel()

	err := notification.SendTestMessageContext(ctx, req.Type, req.Language, req.Config)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "ok",
	})
}

// listChannels reads external notification channels through the storage
// provider and keeps the cosy page-number response. It falls back to the table
// only before the storage bootstrap or while the module is disabled.
func listChannels(c *gin.Context) {
	page := cast.ToInt(c.Query("page"))
	if page < 1 {
		page = 1
	}
	pageSize := cosySettings.AppSettings.PageSize
	if raw := c.Query("page_size"); raw != "" {
		if parsed := cast.ToInt(raw); parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	filters := notifystore.ChannelFilters{Type: c.Query("type"), Language: c.Query("language")}
	if raw := c.Query("enabled"); raw != "" {
		enabled := cast.ToBool(raw)
		filters.Enabled = &enabled
	}

	channels, total, err := notifystore.ListChannels(c.Request.Context(), page, pageSize, filters)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		channels, total = listChannelsDirect(c, page, pageSize, filters)
	} else if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	redactChannelConfigs(c, channels)
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: channels,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func getChannel(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	channel, err := notifystore.GetChannel(c.Request.Context(), id)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		var found model.ExternalNotify
		db := model.UseDB()
		if db != nil {
			err = db.First(&found, id).Error
			channel = &found
		}
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		channel.Config = internalmcp.RedactValues(channel.Config)
	}
	c.JSON(http.StatusOK, channel)
}

func listChannelsDirect(c *gin.Context, page, pageSize int, filters notifystore.ChannelFilters) ([]model.ExternalNotify, int64) {
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return nil, 0
	}
	q := db.Model(&model.ExternalNotify{})
	if filters.Type != "" {
		q = q.Where("type = ?", filters.Type)
	}
	if filters.Language != "" {
		q = q.Where("language = ?", filters.Language)
	}
	if filters.Enabled != nil {
		q = q.Where("enabled = ?", *filters.Enabled)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		cosy.ErrHandler(c, err)
		return nil, 0
	}
	var channels []model.ExternalNotify
	if err := q.Order("id DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&channels).Error; err != nil {
		cosy.ErrHandler(c, err)
		return nil, 0
	}
	return channels, total
}

func redactChannelConfigs(c *gin.Context, channels []model.ExternalNotify) {
	if !internalmcp.IsReadOnlyServiceTokenRequest(c) {
		return
	}
	for index := range channels {
		channels[index].Config = internalmcp.RedactValues(channels[index].Config)
	}
}

// destroyChannel removes a channel through the storage provider. The legacy
// soft delete stays only for a core that never bootstrapped the store.
func destroyChannel(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	err := notifystore.DeleteChannel(c.Request.Context(), id)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		db := model.UseDB()
		if db == nil {
			cosy.ErrHandler(c, errors.New("database is not initialized"))
			return
		}
		if err := db.Delete(&model.ExternalNotify{}, id).Error; err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type channelCreatePayload struct {
	Type        string            `json:"type" binding:"required"`
	Description string            `json:"description"`
	Language    string            `json:"language" binding:"required"`
	Config      map[string]string `json:"config" binding:"required"`
	Enabled     *bool             `json:"enabled"`
}

type channelModifyPayload struct {
	Type        *string           `json:"type"`
	Description *string           `json:"description"`
	Language    *string           `json:"language"`
	Config      map[string]string `json:"config"`
	Enabled     *bool             `json:"enabled"`
}

// createChannel writes a new channel through the storage provider.
func createChannel(c *gin.Context) {
	var body channelCreatePayload
	if !cosy.BindAndValid(c, &body) {
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	channel := &model.ExternalNotify{
		Type: body.Type, Description: body.Description, Language: body.Language,
		Config: body.Config, Enabled: enabled,
	}
	created, err := notifystore.PutChannel(c.Request.Context(), channel)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		createChannelDirect(c, channel)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, created)
}

// modifyChannel applies the provided fields and writes the channel back with
// its current version.
func modifyChannel(c *gin.Context) {
	var body channelModifyPayload
	if !cosy.BindAndValid(c, &body) {
		return
	}
	id := cast.ToUint64(c.Param("id"))
	updated, err := notifystore.UpdateChannel(c.Request.Context(), id, func(channel *model.ExternalNotify) {
		applyChannelPayload(channel, body)
	})
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		modifyChannelDirect(c, id, body)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

func applyChannelPayload(channel *model.ExternalNotify, body channelModifyPayload) {
	if body.Type != nil {
		channel.Type = *body.Type
	}
	if body.Description != nil {
		channel.Description = *body.Description
	}
	if body.Language != nil {
		channel.Language = *body.Language
	}
	if body.Config != nil {
		channel.Config = body.Config
	}
	if body.Enabled != nil {
		channel.Enabled = *body.Enabled
	}
}

func createChannelDirect(c *gin.Context, channel *model.ExternalNotify) {
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return
	}
	if err := db.Create(channel).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, channel)
}

func modifyChannelDirect(c *gin.Context, id uint64, body channelModifyPayload) {
	db := model.UseDB()
	if db == nil {
		cosy.ErrHandler(c, errors.New("database is not initialized"))
		return
	}
	var channel model.ExternalNotify
	if err := db.First(&channel, id).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	applyChannelPayload(&channel, body)
	if err := db.Save(&channel).Error; err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, channel)
}

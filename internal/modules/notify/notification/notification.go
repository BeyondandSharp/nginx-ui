package notification

import (
	"errors"
	"net/http"

	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

func Get(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))

	data, err := notifystore.Get(c.Request.Context(), id)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		n := query.Notification
		data, err = n.FirstByID(id)
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, data)
}

// GetList keeps the cosy page-number response while reading through the
// provider: the provider counts the type filter and the helper walks its cursor
// pages for the requested offset.
func GetList(c *gin.Context) {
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
	var notificationType *int
	if raw := c.Query("type"); raw != "" {
		value := cast.ToInt(raw)
		notificationType = &value
	}
	notifications, total, err := notifystore.List(c.Request.Context(), page, pageSize, notificationType)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		cosy.Core[model.Notification](c).
			SetEqual("type").
			PagingList()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: notifications,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func Destroy(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	err := notifystore.Delete(c.Request.Context(), id)
	if errors.Is(err, notifystore.ErrUnavailable) || errors.Is(err, notifystore.ErrDisabled) {
		cosy.Core[model.Notification](c).Destroy()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func DestroyAll(c *gin.Context) {
	if err := notifystore.DeleteAll(c.Request.Context()); err == nil {
		// Keep the historical auto-increment reset; only the record deletion
		// goes through the provider.
		if db := model.UseDB(); db != nil {
			_ = db.Exec("UPDATE sqlite_sequence SET seq = 0 WHERE name = 'notifications';").Error
		}
		c.JSON(http.StatusOK, gin.H{"message": "ok"})
		return
	} else if !errors.Is(err, notifystore.ErrUnavailable) && !errors.Is(err, notifystore.ErrDisabled) {
		cosy.ErrHandler(c, err)
		return
	}
	db := model.UseDB()
	// remove all records
	err := db.Exec("DELETE FROM notifications").Error

	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	// reset auto increment
	err = db.Exec("UPDATE sqlite_sequence SET seq = 0 WHERE name = 'notifications';").Error

	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "ok",
	})
}

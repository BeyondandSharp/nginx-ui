package usersbase

import (
	"errors"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
	"github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
	"golang.org/x/crypto/bcrypt"
)

func encryptPassword(ctx *cosy.Ctx[model.User]) {
	if ctx.Payload["password"] == nil {
		delete(ctx.Payload, "password")
		return
	}
	pwd := ctx.Payload["password"].(string)
	if pwd != "" {
		pwdBytes, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.DefaultCost)
		if err != nil {
			ctx.AbortWithError(err)
			return
		}
		ctx.Model.Password = string(pwdBytes)
	} else {
		delete(ctx.Payload, "password")
	}
}

func InitManageUserRouter(g *gin.RouterGroup) {
	c := cosy.Api[model.User]("users")

	c.CreateHook(func(c *cosy.Ctx[model.User]) {
		c.BeforeDecodeHook(checkUserMFAPolicy)
		c.BeforeDecodeHook(encryptPassword)
	})

	c.ModifyHook(func(c *cosy.Ctx[model.User]) {
		c.BeforeDecodeHook(checkUserMFAPolicy)
		c.BeforeDecodeHook(func(ctx *cosy.Ctx[model.User]) {
			if settings.NodeSettings.Demo && ctx.ID == 1 {
				ctx.AbortWithError(user.ErrChangeInitUserPwdInDemo)
			}
		})
		c.BeforeDecodeHook(encryptPassword)
		c.ExecutedHook(func(ctx *cosy.Ctx[model.User]) {
			user.InvalidateUserCache(ctx.ID)

			if ctx.Payload["password"] != nil {
				user.DeleteUserTokens(ctx.ID)
				return
			}

			if status, ok := ctx.Payload["status"]; ok && !cast.ToBool(status) {
				user.DeleteUserTokens(ctx.ID)
			}
		})
	})

	c.DestroyHook(func(c *cosy.Ctx[model.User]) {
		c.BeforeExecuteHook(func(ctx *cosy.Ctx[model.User]) {
			if ctx.ID == 1 {
				ctx.AbortWithError(user.ErrCannotRemoveInitUser)
			}
		})
	})

	c.BeforeCreate(middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	c.BeforeModify(middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	c.BeforeDestroy(middleware.RequireInteractiveUser(), middleware.RequireSecureSession())
	c.BeforeRecover(middleware.RequireInteractiveUser(), middleware.RequireSecureSession())

	c.WithoutGet().WithoutGetList()
	c.InitRouter(g)
	g.GET("users", listUsers)
	g.GET("users/:id", getUser)
	g.POST("/users/:id/mfa/reset", middleware.RequireInteractiveUser(), middleware.RequireSecureSession(), middleware.RejectInDemo(), ResetUserMFA)
}

func listUsers(c *gin.Context) {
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
	users, total, err := usersbasestore.List(c.Request.Context(), page, pageSize, usersbasestore.Filters{
		NameLike: c.Query("name"),
	})
	if isUserStorageUnavailable(err) {
		cosy.Core[model.User](c).PagingList()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: users,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func getUser(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	user, err := usersbasestore.Get(c.Request.Context(), id)
	if isUserStorageUnavailable(err) {
		cosy.Core[model.User](c).Get()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, user)
}

func isUserStorageUnavailable(err error) bool {
	return errors.Is(err, usersbasestore.ErrUnavailable) || errors.Is(err, usersbasestore.ErrDisabled)
}

package usersbase

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api"
	usersbasestore "github.com/0xJacky/Nginx-UI/internal/modules/usersbase/store"
	internalUser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"golang.org/x/crypto/bcrypt"
)

func verifyCurrentPassword(c *gin.Context, password string) bool {
	user := api.CurrentUser(c)
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"message": "Current password is invalid",
		})
		return false
	}

	return true
}

func GetCurrentUser(c *gin.Context) {
	user := api.CurrentUser(c)
	c.JSON(http.StatusOK, user)
}

func UpdateCurrentUser(c *gin.Context) {
	var body struct {
		Name     string `json:"name"`
		Language string `json:"language"`
	}
	if !cosy.BindAndValid(c, &body) {
		return
	}

	user := api.CurrentUser(c)
	if body.Name != "" {
		user.Name = body.Name
	}
	if body.Language != "" {
		user.Language = body.Language
	}

	updated, err := usersbasestore.UpdateUser(c.Request.Context(), user.ID, func(stored *model.User) {
		if body.Name != "" {
			stored.Name = body.Name
		}
		if body.Language != "" {
			stored.Language = body.Language
		}
	})
	if isUserStorageUnavailable(err) {
		db := cosy.UseDB(c)
		if err := db.Where("id = ?", user.ID).Updates(&model.User{
			Name: user.Name, Language: user.Language,
		}).Error; err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		internalUser.InvalidateUserCache(user.ID)
		c.JSON(http.StatusOK, user)
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	internalUser.InvalidateUserCache(user.ID)
	c.JSON(http.StatusOK, updated)
}

func UpdateCurrentUserPassword(c *gin.Context) {
	var json struct {
		OldPassword string `json:"old_password" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}

	if !cosy.BindAndValid(c, &json) {
		return
	}

	user := api.CurrentUser(c)
	if !verifyCurrentPassword(c, json.OldPassword) {
		return
	}

	user.Password = json.NewPassword

	pwdBytes, err := bcrypt.GenerateFromPassword([]byte(user.Password), bcrypt.DefaultCost)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	db := cosy.UseDB(c)
	err = db.Where("id = ?", user.ID).Updates(&model.User{
		Password: string(pwdBytes),
	}).Error
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	internalUser.DeleteUserTokens(user.ID)
	c.JSON(http.StatusOK, gin.H{
		"message": "ok",
	})
}

func UpdateCurrentUserLanguage(c *gin.Context) {
	var json struct {
		Language string `json:"language" binding:"required"`
	}

	if !cosy.BindAndValid(c, &json) {
		return
	}

	user := api.CurrentUser(c)
	user.Language = json.Language

	if _, err := usersbasestore.UpdateUser(c.Request.Context(), user.ID, func(stored *model.User) {
		stored.Language = json.Language
	}); err != nil {
		if !isUserStorageUnavailable(err) {
			cosy.ErrHandler(c, err)
			return
		}
		db := cosy.UseDB(c)
		if err := db.Where("id = ?", user.ID).Updates(&model.User{
			Language: json.Language,
		}).Error; err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}

	internalUser.InvalidateUserCache(user.ID)
	c.JSON(http.StatusOK, gin.H{
		"language": json.Language,
	})
}

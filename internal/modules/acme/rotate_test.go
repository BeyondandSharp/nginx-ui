package acme

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupAcmeUserDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AcmeUser{}))
	query.SetDefault(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

func TestRotateAcmeUserPersistsNewKey(t *testing.T) {
	db := setupAcmeUserDB(t)
	user := &model.AcmeUser{
		Name: "rotate", Email: "rotate@example.com",
		Registration: model.AcmeRegistration{URI: "https://ca.example/acct/1"},
		Key: model.PrivateKey{
			X: big.NewInt(1), Y: big.NewInt(2), D: big.NewInt(3),
		},
	}
	require.NoError(t, db.Create(user).Error)

	original := rotateAccountKey
	t.Cleanup(func() { rotateAccountKey = original })
	rotateAccountKey = func(candidate *model.AcmeUser) error {
		candidate.Key = model.PrivateKey{
			X: big.NewInt(7), Y: big.NewInt(8), D: big.NewInt(9),
		}
		return nil
	}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/acme_users/"+strconv.FormatUint(user.ID, 10)+"/rotate", nil)
	context.Params = gin.Params{{Key: "id", Value: strconv.FormatUint(user.ID, 10)}}

	RotateAcmeUser(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var stored model.AcmeUser
	require.NoError(t, db.First(&stored, user.ID).Error)
	require.Equal(t, "7", stored.Key.X.String())
	require.Equal(t, "9", stored.Key.D.String())
	require.Equal(t, "https://ca.example/acct/1", stored.Registration.URI)
}

func TestRotateAcmeUserRejectsUnregisteredAccount(t *testing.T) {
	db := setupAcmeUserDB(t)
	user := &model.AcmeUser{Name: "unregistered", Email: "new@example.com"}
	require.NoError(t, db.Create(user).Error)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/acme_users/"+strconv.FormatUint(user.ID, 10)+"/rotate", nil)
	context.Params = gin.Params{{Key: "id", Value: strconv.FormatUint(user.ID, 10)}}

	RotateAcmeUser(context)

	require.NotEqual(t, http.StatusOK, recorder.Code)
	var stored model.AcmeUser
	require.NoError(t, db.First(&stored, user.ID).Error)
	require.Nil(t, stored.Key.D)
}

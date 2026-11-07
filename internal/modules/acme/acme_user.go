package acme

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"

	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	acmestore "github.com/0xJacky/Nginx-UI/internal/modules/acme/store"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/acme"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

type redactedAcmeUser struct {
	model.Model
	Name              string                 `json:"name"`
	Email             string                 `json:"email"`
	CADir             string                 `json:"ca_dir"`
	Registration      model.AcmeRegistration `json:"registration"`
	Proxy             string                 `json:"proxy"`
	RegisterOnStartup bool                   `json:"register_on_startup"`
}

func redactAcmeUser(user *model.AcmeUser) redactedAcmeUser {
	return redactedAcmeUser{
		Model:             user.Model,
		Name:              user.Name,
		Email:             user.Email,
		CADir:             user.CADir,
		Registration:      user.Registration,
		Proxy:             user.Proxy,
		RegisterOnStartup: user.RegisterOnStartup,
	}
}

// rotateAccountKey is a seam so the handler can be tested without a CA.
var rotateAccountKey = func(user *model.AcmeUser) error {
	return user.RotateKey()
}

// RotateAcmeUser changes the ACME account key with the upstream CA. Rotation
// keeps the account and its registration; only the key pair changes.
func RotateAcmeUser(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	u := query.AcmeUser
	user, err := u.FirstByID(id)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if nodecontext.IsRuntime(c) {
		if err := rotateRuntimeAcmeUser(c, user); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	} else if err := rotateAccountKey(user); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if _, err := u.Where(u.ID.Eq(id)).Updates(user); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, user)
}

func rotateRuntimeAcmeUser(c *gin.Context, user *model.AcmeUser) error {
	if user.Registration.URI == "" {
		return errors.New("ACME account is not registered")
	}
	node, ok := nodecontext.Node(c)
	if !ok {
		return errors.New("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return err
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "acme-node"); err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(user.GetPrivateKey())
	if err != nil {
		return err
	}
	accountKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	regBody, _ := json.Marshal(user.Registration.Body)
	var reg map[string]any
	_ = json.Unmarshal(regBody, &reg)
	reg["accountURL"] = user.Registration.URI
	registration, _ := json.Marshal(reg)
	raw, err := nodemodule.RunWith(c.Request.Context(), node, client, "acme-node", "acme.rotate_key", map[string]any{
		"email": user.Email, "ca_dir": user.CADir, "proxy": user.Proxy,
		"account_key_pem": string(accountKey), "registration": string(registration),
	}, nodemodule.Options{Sensitive: true})
	if err != nil {
		return err
	}
	var result struct {
		OK     bool   `json:"ok"`
		Error  string `json:"error"`
		KeyPEM string `json:"key_pem"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	if !result.OK {
		return errors.New(result.Error)
	}
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(result.KeyPEM))
	if err != nil {
		return err
	}
	privateKey, ok := signer.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("ACME module returned an unsupported account key")
	}
	user.Key = model.PrivateKey{X: privateKey.PublicKey.X, Y: privateKey.PublicKey.Y, D: privateKey.D}
	return nil
}

func GetAcmeUser(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	user, err := acmestore.Get(c.Request.Context(), id)
	if isStorageUnavailable(err) {
		u := query.AcmeUser
		user, err = u.FirstByID(id)
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if internalmcp.IsServiceTokenRequest(c) {
		c.JSON(http.StatusOK, redactAcmeUser(user))
		return
	}
	c.JSON(http.StatusOK, user)
}

func CreateAcmeUser(c *gin.Context) {
	cosy.Core[model.AcmeUser](c).SetValidRules(gin.H{
		"name":                "required",
		"email":               "required,email",
		"ca_dir":              "omitempty",
		"proxy":               "omitempty",
		"register_on_startup": "omitempty",
		"eab_key_id":          "omitempty",
		"eab_hmac_key":        "omitempty",
	}).BeforeExecuteHook(func(ctx *cosy.Ctx[model.AcmeUser]) {
		if ctx.Model.CADir == "" {
			ctx.Model.CADir = settings.CertSettings.GetCADir()
		}
		if nodecontext.IsRuntime(ctx.Context) {
			if err := registerRuntimeAcmeUser(ctx.Context, &ctx.Model); err != nil {
				ctx.AbortWithError(err)
			}
			return
		}
		err := ctx.Model.Register()
		if err != nil {
			ctx.AbortWithError(err)
			return
		}
	}).Create()
}

func ModifyAcmeUser(c *gin.Context) {
	cosy.Core[model.AcmeUser](c).SetValidRules(gin.H{
		"name":                "omitempty",
		"email":               "omitempty,email",
		"ca_dir":              "omitempty",
		"proxy":               "omitempty",
		"register_on_startup": "omitempty",
		"eab_key_id":          "omitempty",
		"eab_hmac_key":        "omitempty",
	}).BeforeExecuteHook(func(ctx *cosy.Ctx[model.AcmeUser]) {
		if ctx.Model.CADir == "" {
			ctx.Model.CADir = settings.CertSettings.GetCADir()
		}

		if ctx.OriginModel.Email != ctx.Model.Email ||
			ctx.OriginModel.CADir != ctx.Model.CADir {
			if nodecontext.IsRuntime(ctx.Context) {
				if err := registerRuntimeAcmeUser(ctx.Context, &ctx.Model); err != nil {
					ctx.AbortWithError(err)
				}
				return
			}
			err := ctx.Model.Register()
			if err != nil {
				ctx.AbortWithError(err)
				return
			}
		}
	}).Modify()
}

func GetAcmeUserList(c *gin.Context) {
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
	users, total, err := acmestore.List(c.Request.Context(), page, pageSize, acmestore.Filters{
		NameLike: c.Query("name"), EmailLike: c.Query("email"),
	})
	if isStorageUnavailable(err) {
		core := cosy.Core[model.AcmeUser](c).SetFussy("name", "email")
		if internalmcp.IsServiceTokenRequest(c) {
			core.SetTransformer(redactAcmeUser)
		}
		core.PagingList()
		return
	}
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	var data any = users
	if internalmcp.IsServiceTokenRequest(c) {
		redacted := make([]redactedAcmeUser, 0, len(users))
		for index := range users {
			redacted = append(redacted, redactAcmeUser(&users[index]))
		}
		data = redacted
	}
	c.JSON(http.StatusOK, cosyModel.DataList{
		Data: data,
		Pagination: cosyModel.Pagination{
			Total: total, PerPage: pageSize, CurrentPage: page,
			TotalPages: cosyModel.TotalPage(total, pageSize),
		},
	})
}

func isStorageUnavailable(err error) bool {
	return errors.Is(err, acmestore.ErrUnavailable) || errors.Is(err, acmestore.ErrDisabled)
}

func DestroyAcmeUser(c *gin.Context) {
	cosy.Core[model.AcmeUser](c).Destroy()
}

func RecoverAcmeUser(c *gin.Context) {
	cosy.Core[model.AcmeUser](c).Recover()
}

func RegisterAcmeUser(c *gin.Context) {
	id := cast.ToUint64(c.Param("id"))
	u := query.AcmeUser
	user, err := u.FirstByID(id)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if nodecontext.IsRuntime(c) {
		if err := registerRuntimeAcmeUser(c, user); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		if _, err := u.Where(u.ID.Eq(id)).Updates(user); err != nil {
			cosy.ErrHandler(c, err)
			return
		}
		c.JSON(http.StatusOK, user)
		return
	}
	err = user.Register()
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	_, err = u.Where(u.ID.Eq(id)).Updates(user)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, user)
}

func registerRuntimeAcmeUser(c *gin.Context, user *model.AcmeUser) error {
	node, ok := nodecontext.Node(c)
	if !ok {
		return errors.New("runtime node context is missing")
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return err
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "acme-node"); err != nil {
		return err
	}
	raw, err := nodemodule.RunWith(c.Request.Context(), node, client, "acme-node", "acme.register", map[string]any{
		"email": user.Email, "ca_dir": user.CADir, "proxy": user.Proxy,
		"eab_key_id": user.EABKeyID, "eab_hmac_key": user.EABHMACKey,
	}, nodemodule.Options{Sensitive: true})
	if err != nil {
		return err
	}
	var result struct {
		OK           bool   `json:"ok"`
		Error        string `json:"error"`
		KeyPEM       string `json:"key_pem"`
		Registration string `json:"registration"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	if !result.OK {
		return errors.New(result.Error)
	}
	signer, err := certcrypto.ParsePEMPrivateKey([]byte(result.KeyPEM))
	if err != nil {
		return err
	}
	privateKey, ok := signer.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("ACME module returned an unsupported account key")
	}
	var reg struct {
		acme.Account
		Location string `json:"accountURL"`
	}
	if err := json.Unmarshal([]byte(result.Registration), &reg); err != nil {
		return err
	}
	user.Key = model.PrivateKey{X: privateKey.PublicKey.X, Y: privateKey.PublicKey.Y, D: privateKey.D}
	user.Registration = model.AcmeRegistration{Body: reg.Account, URI: reg.Location}
	return nil
}

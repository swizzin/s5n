package apps

import (
	"context"
	"net/url"
)

// embyClientHeader: a sign-in without one is refused
// (https://dev.emby.media/doc/restapi/User-Authentication.html).
const embyClientHeader = `Emby Client="s5n", Device="box", DeviceId="s5n-box", Version="1.0"`

// Emby is a server box has no account of its own on (#275).
type Emby struct {
	client *Client
}

func NewEmby(baseURL string, h Doer) *Emby {
	return &Emby{client: NewClient(baseURL, h)}
}

func (e *Emby) ChangePassword(ctx context.Context, login, current, next string) error {
	id, err := e.signIn(ctx, login, current)
	if err != nil {
		return err
	}
	return e.client.Post(ctx, "/emby/Users/"+url.PathEscape(id)+"/Password",
		map[string]any{"Id": id, "CurrentPw": current, "NewPw": next, "ResetPassword": false}, nil)
}

func (e *Emby) SignIn(ctx context.Context, login, password string) error {
	_, err := e.signIn(ctx, login, password)
	return err
}

func (e *Emby) signIn(ctx context.Context, login, password string) (string, error) {
	e.client.Header.Del("X-Emby-Token")
	e.client.Header.Set("X-Emby-Authorization", embyClientHeader)
	var out struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			ID string `json:"Id"`
		} `json:"User"`
	}
	err := e.client.Post(ctx, "/emby/Users/AuthenticateByName", map[string]string{"Username": login, "Pw": password}, &out)
	if IsUnauthorized(err) {
		return "", &LoginRejectedError{App: "emby", Username: login}
	}
	if err != nil {
		return "", err
	}
	e.client.Header.Set("X-Emby-Token", out.AccessToken)
	return out.User.ID, nil
}

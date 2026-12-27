package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // the three kinds of a picture
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"

	"github.com/cortexobscura/orca-bridges/deltachat/internal/deltachat"
)

const (
	maxPicture = 10 << 20
	maxSide    = 8000
	// Core keeps a picture as it is up to these limits, and makes a smaller still
	// one of a larger one: BALANCED_AVATAR_SIZE and _BYTES in its constants.rs.
	avatarSide  = 512
	avatarBytes = 60_000
)

// avatar says which picture core has. Core can change a picture, so its copy
// cannot be compared with the file.
type avatar struct {
	Digest string `json:"sha256"` // of the file that the owner of the folder set
	Copy   string `json:"copy"`   // the name of the copy of core
	// Refused is true when core did not take this file.
	Refused bool `json:"refused,omitempty"`
}

// picture is the file of the configuration. The digest is "" when there is none.
type picture struct {
	path, digest string
	// still is true for a GIF that core makes a still picture of.
	still bool
}

const sayStill = "the avatar is a gif over a limit of core, so it will not move: at most 60000 bytes and 512 x 512 pixels"

// readAvatar looks at the file. A problem is a text for the log and the status,
// and has no path in it.
func (f *Folder) readAvatar() (p picture, problem string) {
	if f.config.Avatar == "" {
		return p, ""
	}
	if p.path = f.config.Avatar; !filepath.IsAbs(p.path) {
		p.path = filepath.Join(f.dir, p.path)
	}
	info, err := os.Stat(p.path)
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a file")
	}
	var b []byte
	if err == nil {
		b, err = readLimited(p.path, maxPicture)
	}
	if err != nil && len(b) <= maxPicture {
		return picture{}, "the avatar file is not there or cannot be read. the account keeps the picture that it has"
	}
	if err != nil {
		return picture{}, fmt.Sprintf("the avatar file is too large: at most %d MB. the account keeps the picture that it has", maxPicture>>20)
	}
	c, kind, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return picture{}, "the avatar file is no png, jpeg or gif picture. the account keeps the picture that it has"
	}
	if c.Width > maxSide || c.Height > maxSide {
		return picture{}, fmt.Sprintf("the avatar is too large: at most %d pixels on each side. the account keeps the picture that it has", maxSide)
	}
	sum := sha256.Sum256(b)
	p.digest = hex.EncodeToString(sum[:])
	if p.still = kind == "gif" && (len(b) > avatarBytes || c.Width > avatarSide || c.Height > avatarSide); p.still {
		problem = sayStill
	}
	return p, problem
}

// profile gives the account the name, the bio and the picture of config.json. It
// changes only what is different, because core sends a new picture to the owner
// again. notes has what is wrong with the settings; that stops nothing.
func (f *Folder) profile(ctx context.Context, c Core, account uint32, old *avatar) (now *avatar, notes []string, err error) {
	refused := func(err error, what string) error {
		if _, ok := errors.AsType[*deltachat.RPCError](err); ok {
			notes = append(notes, "core refused the "+what+" of config.json")
			return nil
		}
		return err
	}
	for _, s := range [][3]string{{"displayname", f.config.DisplayName, "display_name"}, {"selfstatus", f.config.Bio, "bio"}} {
		is, err := c.Config(ctx, account, s[0])
		switch {
		case err != nil || is == s[1]:
		case s[1] == "":
			err = c.UnsetConfig(ctx, account, s[0])
		default:
			err = c.SetConfig(ctx, account, s[0], s[1])
		}
		if err = refused(err, s[2]); err != nil {
			return old, notes, err
		}
	}

	p, problem := f.readAvatar()
	if problem != "" {
		notes = append(notes, problem)
	}
	if p.digest == "" && problem != "" {
		return old, notes, nil
	}
	has, err := c.Config(ctx, account, "selfavatar")
	if err != nil {
		return old, notes, refused(err, "avatar")
	}
	if p.digest == "" {
		if has != "" {
			err = c.UnsetConfig(ctx, account, "selfavatar")
		}
		return nil, notes, refused(err, "avatar")
	}
	if old != nil && has != "" && old.Digest == p.digest && old.Copy == filepath.Base(has) {
		return old, notes, nil
	}
	if err = c.SetConfig(ctx, account, "selfavatar", p.path); err != nil {
		return &avatar{Digest: p.digest, Refused: true}, notes, refused(err, "avatar")
	}
	if has, err = c.Config(ctx, account, "selfavatar"); err != nil {
		return old, notes, err
	}
	return &avatar{Digest: p.digest, Copy: filepath.Base(has)}, notes, nil
}

package deployment

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"webtyp.com/crypto/asym"
	"webtyp.com/deploy"
	"webtyp.com/env"
	"webtyp.com/keyring"
	keyringauto "webtyp.com/keyring/auto"
	"webtyp.com/selfupdate"
)

// KeyPublisher is the entry of the person's keyring with the key that signs the versions this computer builds. It is
// made the first time it is needed and never leaves the keyring; the servers get its public half.
const KeyPublisher = "deploy_publisher_key"

// ErrPublisherKey: the entry KeyPublisher is damaged. Deleting it makes a new one, which each server must be told.
var ErrPublisherKey = errors.New("the key that signs this computer's versions is damaged in the keyring: delete " + KeyPublisher)

type publisherKey struct {
	private []byte
	public  string // selfupdate.EncodePublisher
}

// publisherKeyOf reads the key from kr, or makes it. Both halves are one entry: they cannot get out of step.
func publisherKeyOf(kr *keyring.Keyring) (publisherKey, error) {
	stored, err := keyOrEmpty(kr, KeyPublisher)
	if err != nil {
		return publisherKey{}, err
	}
	if stored == "" {
		public, private, err := asym.GenerateKeyPair()
		if err != nil {
			return publisherKey{}, err
		}
		text, err := selfupdate.EncodePublisher(public)
		if err != nil {
			return publisherKey{}, err
		}
		stored = base64.StdEncoding.EncodeToString(private) + " " + text
		if err := kr.Set(KeyPublisher, stored); err != nil {
			return publisherKey{}, fmt.Errorf("save %s: %w", KeyPublisher, err)
		}
	}
	half, public, ok := strings.Cut(stored, " ")
	private, err := base64.StdEncoding.DecodeString(half)
	if !ok || err != nil || len(private) == 0 {
		return publisherKey{}, ErrPublisherKey
	}
	return publisherKey{private: private, public: public}, nil
}

// onLAN is the server of destination (user@server) at its address of the local network.
func onLAN(destination, lanAddress string) string {
	user, _, ok := strings.Cut(destination, "@")
	if !ok {
		user = selfupdate.UserDeploy
	}
	return user + "@" + lanAddress
}

// serverTakesFrom reports whether the server of the project already takes, through mode m, what this computer sends.
// It changes nothing and makes no key: a computer without one was never added to a server.
func serverTakesFrom(rootDir string, m Mode) bool {
	personal := keyringauto.OpenKeyring(keyring.PersonalService)
	if stored, err := keyOrEmpty(personal, KeyPublisher); err != nil || stored == "" {
		return false
	}
	key, err := publisherKeyOf(personal)
	return err == nil && serverKnows(rootDir, m, key.public)
}

// serverKnows asks the server, reached as m does, whether publicKey may send it versions of the project.
func serverKnows(rootDir string, m Mode, publicKey string) bool {
	plan, err := deploy.Scan(rootDir)
	if err != nil {
		return false
	}
	dotEnv := filepath.Join(rootDir, selfupdate.FileEnv)
	destination, _ := env.LookupAt(selfupdate.EnvServerSSH, dotEnv)
	if m.onLAN {
		lanAddress, _ := env.LookupAt(selfupdate.EnvLANAddress, dotEnv)
		destination = onLAN(destination, lanAddress)
	}
	target, err := selfupdate.NewTarget(selfupdate.TargetConfig{RootDir: rootDir, Repo: repoOf(rootDir), ServerSSH: destination,
		Direct: &selfupdate.Direct{Publisher: publicKey, Package: func(string) ([]byte, error) { return nil, selfupdate.ErrSentVersion }}})
	return err == nil && target.Ready(plan)
}

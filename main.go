// madlibrarian-lambda responds to HTTP quote lookups
package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/akerl/github-auth-lambda/auth"
	"github.com/akerl/github-auth-lambda/session"
	"github.com/akerl/go-lambda/apigw/events"
	"github.com/akerl/go-lambda/mux"
	"github.com/akerl/go-lambda/mux/receivers/slack"
	"github.com/akerl/go-lambda/s3"
	"github.com/akerl/madlibrarian/utils"
	slackapi "github.com/slack-go/slack"
)

type cachedStory struct {
	Timestamp int64
	Story     *utils.Story
}

type storySet map[string]*cachedStory
type bucketSet map[string]storySet

var cache = make(bucketSet)
var sm *session.Manager

func cacheStory(bucketName, storyName string) (*utils.Story, error) {
	if cache[bucketName] == nil {
		cache[bucketName] = make(storySet)
	}
	cs := cache[bucketName][storyName]
	if cs == nil || cs.Timestamp+config.RefreshRate < time.Now().Unix() {
		storyObject := fmt.Sprintf("meta/%s.yml", storyName)

		storyObj, err := s3.GetObject(bucketName, storyObject)
		if err != nil {
			return &utils.Story{}, errors.New("config not found")
		}

		story, err := utils.NewStoryFromText(storyObj)
		if err != nil {
			return &utils.Story{}, errors.New("failed to parse config")
		}
		cache[bucketName][storyName] = &cachedStory{
			Timestamp: time.Now().Unix(),
			Story:     &story,
		}
	}
	return cache[bucketName][storyName].Story, nil
}

func parseStory(req events.Request) (bucket string, story string, err error) {
	params := events.Params{Request: &req}
	bucket = params.Lookup("bucket")
	story = params.Lookup("path")

	if bucket == "" || story == "" {
		return "", "", errors.New("settings not provided")
	}
	return bucket, story, nil
}

//revive:disable-next-line:cognitive-complexity
func aclCheck(aclName string, sess session.Session) bool {
	acl, ok := config.ACLs[aclName]
	if !ok {
		acl = config.ACLs["default"]
	}

	for _, aclEntry := range acl {
		if aclEntry == "anonymous" {
			return true
		}
		aclSlice := strings.SplitN(aclEntry, "/", 2)
		userOrgTeams, ok := sess.Memberships[aclSlice[0]]
		if ok {
			if len(aclSlice) == 1 {
				return true
			}
			for _, userTeam := range userOrgTeams {
				if userTeam == aclSlice[1] {
					return true
				}
			}
		}
	}
	return false
}

func aclFunc(req events.Request, sess session.Session) (bool, error) {
	bucketName, storyName, err := parseStory(req)
	if err != nil {
		return false, err
	}

	aclName := fmt.Sprintf("%s/%s", bucketName, storyName)
	if aclCheck(aclName, sess) {
		return true, nil
	}

	return false, nil
}

func loadQuote(req events.Request) (string, error) {
	bucketName, storyName, err := parseStory(req)
	if err != nil {
		return "", err
	}

	story, err := cacheStory(bucketName, storyName)
	if err != nil {
		return "", err
	}

	quote, err := story.Generate()
	if err != nil {
		return "", errors.New("failed to generate quote")
	}

	return quote, nil
}

func loadTextQuote(req events.Request) (events.Response, error) {
	body, err := loadQuote(req)
	if err != nil {
		return events.Response{}, err
	}
	return events.Succeed(body)
}

func loadSlackQuote(req events.Request) (*slackapi.Msg, error) {
	body, err := loadQuote(req)
	if err != nil {
		return &slackapi.Msg{}, err
	}
	return &slackapi.Msg{
		Text:         body,
		ResponseType: "in_channel",
	}, nil
}

func main() {
	var err error
	config, err = loadConfig()
	if err != nil {
		panic(err)
	}

	sm = &session.Manager{
		Name:     "session",
		SignKey:  config.SignKey,
		EncKey:   config.EncKey,
		Lifetime: config.Lifetime,
		Domain:   config.Domain,
	}

	githubAuth := auth.SessionCheck{
		SessionManager: *sm,
		AuthURL:        config.AuthURL,
		ACLHandler:     aclFunc,
	}

	d := mux.NewDispatcher(
		&slack.Handler{
			HandleFunc:    loadSlackQuote,
			SigningTokens: config.SlackTokens,
		},
		&mux.SimpleReceiver{
			HandleFunc: loadTextQuote,
			AuthFunc:   githubAuth.AuthFunc,
		},
	)
	mux.Start(d)
}

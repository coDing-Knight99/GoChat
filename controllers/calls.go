package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/GetStream/getstream-go/v8"
	"github.com/coDing-Knight99/GoChat/middleware"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type CallController struct {
	stream *getstream.Stream
	users  *mongo.Collection
}

type CallStream struct {
	Api_key string `json:"api_key"`
	Token   string `json:"token"`
	User_id string `json:"user_id"`
}

func NewCallController(stream *getstream.Stream, users *mongo.Collection) *CallController {
	return &CallController{stream: stream, users: users}
}

const maxCallMembers = 20

// callRecipients normalizes the selected usernames and checks that they exist.
func (c *CallController) callRecipients(ctx context.Context, caller string, names []string) ([]string, error) {
	seen := map[string]bool{caller: true}
	var recipients []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		recipients = append(recipients, name)
	}
	if len(recipients) == 0 || len(recipients) >= maxCallMembers {
		return nil, errors.New("invalid number of recipients")
	}
	count, err := c.users.CountDocuments(ctx, bson.M{"userID": bson.M{"$in": recipients}})
	if err != nil {
		return nil, err
	}
	if count != int64(len(recipients)) {
		return nil, mongo.ErrNoDocuments
	}
	return recipients, nil
}

// Invite creates a call for one or more GoChat contacts.
func (c *CallController) Invite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c.stream == nil {
		http.Error(w, "Calling is not configured", http.StatusServiceUnavailable)
		return
	}
	caller, ok := r.Context().Value(middleware.UserIDKey).(string)
	if !ok || caller == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var input struct {
		Username  string   `json:"username"`
		Usernames []string `json:"usernames"`
		Video     bool     `json:"video"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "Invalid call recipient", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if input.Username != "" {
		input.Usernames = append(input.Usernames, input.Username)
	}
	recipients, err := c.callRecipients(ctx, caller, input.Usernames)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			http.Error(w, "Contact not found", http.StatusNotFound)
		} else {
			http.Error(w, "Invalid call recipients", http.StatusBadRequest)
		}
		return
	}

	// Stream call members must exist in the Stream application.
	users := map[string]getstream.UserRequest{caller: {ID: caller}}
	members := []getstream.MemberRequest{{UserID: caller}}
	for _, name := range recipients {
		users[name] = getstream.UserRequest{ID: name}
		members = append(members, getstream.MemberRequest{UserID: name})
	}
	_, err = c.stream.UpdateUsers(ctx, &getstream.UpdateUsersRequest{Users: users})
	if err != nil {
		log.Println("Stream user sync failed:", err)
		http.Error(w, "Calling service unavailable", http.StatusBadGateway)
		return
	}
	callType := "audio_call"
	if input.Video {
		callType = "default"
	}
	callID := bson.NewObjectID().Hex()
	_, err = c.stream.Video().GetOrCreateCall(ctx, callType, callID, &getstream.GetOrCreateCallRequest{
		Video: &input.Video,
		Data: &getstream.CallRequest{
			CreatedByID: &caller,
			Video:       &input.Video,
			Members:     members,
		},
	})
	if err != nil {
		log.Println("Stream call invitation failed:", err)
		http.Error(w, "Could not start call", http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"id": callID, "type": callType})
}

// AddParticipants adds and rings contacts in an existing call.
func (c *CallController) AddParticipants(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c.stream == nil {
		http.Error(w, "Calling is not configured", http.StatusServiceUnavailable)
		return
	}
	caller, ok := r.Context().Value(middleware.UserIDKey).(string)
	if !ok || caller == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var input struct {
		ID        string   `json:"id"`
		Type      string   `json:"type"`
		Usernames []string `json:"usernames"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil ||
		(input.Type != "default" && input.Type != "audio_call") {
		http.Error(w, "Invalid call", http.StatusBadRequest)
		return
	}
	if _, err := bson.ObjectIDFromHex(input.ID); err != nil {
		http.Error(w, "Invalid call ID", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	recipients, err := c.callRecipients(ctx, caller, input.Usernames)
	if err != nil {
		http.Error(w, "Invalid call recipients", http.StatusBadRequest)
		return
	}
	call := c.stream.Video().Call(input.Type, input.ID)
	limit := maxCallMembers
	info, err := call.Get(ctx, &getstream.GetCallRequest{MembersLimit: &limit})
	if err != nil {
		log.Println("Could not load call:", err)
		http.Error(w, "Call unavailable", http.StatusBadGateway)
		return
	}
	existing := make(map[string]bool)
	for _, member := range info.Data.Members {
		existing[member.UserID] = true
	}
	if !existing[caller] {
		http.Error(w, "Not a call member", http.StatusForbidden)
		return
	}
	newNames := make([]string, 0, len(recipients))
	for _, name := range recipients {
		if !existing[name] {
			newNames = append(newNames, name)
		}
	}
	if len(existing)+len(newNames) > maxCallMembers {
		http.Error(w, "Call participant limit reached", http.StatusBadRequest)
		return
	}
	if len(newNames) > 0 {
		users := make(map[string]getstream.UserRequest)
		members := make([]getstream.MemberRequest, 0, len(newNames))
		for _, name := range newNames {
			users[name] = getstream.UserRequest{ID: name}
			members = append(members, getstream.MemberRequest{UserID: name})
		}
		if _, err = c.stream.UpdateUsers(ctx, &getstream.UpdateUsersRequest{Users: users}); err == nil {
			_, err = call.UpdateCallMembers(ctx, &getstream.UpdateCallMembersRequest{UpdateMembers: &members})
		}
		if err != nil {
			log.Println("Could not add call members:", err)
			http.Error(w, "Could not add participants", http.StatusBadGateway)
			return
		}
	}
	video := input.Type == "default"
	if _, err := call.Ring(ctx, &getstream.RingCallRequest{MembersIds: &recipients, Video: &video}); err != nil {
		log.Println("Could not ring call members:", err)
		http.Error(w, "Could not ring participants", http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *CallController) Session(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c.stream == nil {
		http.Error(w, "Calling is not configured", http.StatusServiceUnavailable)
		return
	}
	userID, ok := r.Context().Value(middleware.UserIDKey).(string)
	if !ok || userID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	token, err := c.stream.CreateToken(userID)
	if err != nil {
		log.Println("Stream token generation failed:", err)
		http.Error(w, "Could not generate call session", http.StatusInternalServerError)
		return
	}
	session := CallStream{
		Api_key: c.stream.ApiKey(),
		Token:   token,
		User_id: userID,
	}
	json.NewEncoder(w).Encode(session)
}

package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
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

// Invite creates a call and rings the selected GoChat contact.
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
		Username string `json:"username"`
		Video    bool   `json:"video"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Username == "" || input.Username == caller {
		http.Error(w, "Invalid call recipient", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := c.users.FindOne(ctx, bson.M{"userID": input.Username}).Err(); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			http.Error(w, "Contact not found", http.StatusNotFound)
		} else {
			log.Println("Call contact lookup failed:", err)
			http.Error(w, "Could not find contact", http.StatusInternalServerError)
		}
		return
	}

	// Stream call members must exist in the Stream application.
	_, err := c.stream.UpdateUsers(ctx, &getstream.UpdateUsersRequest{
		Users: map[string]getstream.UserRequest{
			caller:         {ID: caller},
			input.Username: {ID: input.Username},
		},
	})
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
	ring := true
	_, err = c.stream.Video().GetOrCreateCall(ctx, callType, callID, &getstream.GetOrCreateCallRequest{
		Ring:  &ring,
		Video: &input.Video,
		Data: &getstream.CallRequest{
			CreatedByID: &caller,
			Video:       &input.Video,
			Members:     []getstream.MemberRequest{{UserID: caller}, {UserID: input.Username}},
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
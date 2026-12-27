package main

import (
	"log"
	"net/http"
	"os"

	"github.com/GetStream/getstream-go/v8"
	"github.com/coDing-Knight99/GoChat/controllers"
	"github.com/coDing-Knight99/GoChat/db"
	"github.com/coDing-Knight99/GoChat/middleware"
	"github.com/coDing-Knight99/GoChat/models"
	"github.com/coDing-Knight99/GoChat/workers"
	"github.com/joho/godotenv"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

func main() {
	godotenv.Load()
	var client *mongo.Client
	client = db.ConnectDB()
	if client == nil {
		log.Println("Mongo DB Connection Failed")
		return
	}
	msgcollection := client.Database("test").Collection("Message")
	userCollection := client.Database("test").Collection("Users")
	var googleOAuthConfig = &oauth2.Config{
		ClientID:     os.Getenv("GOOGLE_CLIENT_ID"),
		ClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"),
		RedirectURL:  os.Getenv("GOOGLE_REDIRECT_URL"),

		Scopes: []string{
			"openid",
			"email",
			"profile",
		},

		Endpoint: google.Endpoint,
	}
	var streamClient *getstream.Stream
	if key, secret := os.Getenv("STREAM_API_KEY"), os.Getenv("STREAM_API_SECRET"); key != "" && secret != "" {
		var err error
		streamClient, err = getstream.NewClient(key, secret)
		if err != nil {
			log.Println("Stream initialization failed:", err)
			streamClient = nil
		} else {
			// Initialize the video client before serving concurrent requests.
			streamClient.Video()
		}
	}
	callController := controllers.NewCallController(streamClient, userCollection)
	var rdb *redis.Client
	rdb = db.ConnectRedis()
	if rdb == nil {
		log.Println("Redis configuration is invalid")
		return
	}
	h := models.NewHub(rdb)
	go h.StartHub()
	w := workers.NewDBWorker(rdb, msgcollection)
	go w.Start()
	mux := http.NewServeMux()
	oauthController := controllers.NewOauthController(googleOAuthConfig)
	mux.HandleFunc("/auth/google", func(w http.ResponseWriter, r *http.Request) {
		oauthController.GoogleLogin(w, r)
	})
	mux.HandleFunc("/auth/google/callback", func(w http.ResponseWriter, r *http.Request) {
		oauthController.GoogleCallback(w, r)
	})
	mux.HandleFunc("/calls/invite", middleware.VerifyToken(callController.Invite))
	mux.HandleFunc("/calls/participants", middleware.VerifyToken(callController.AddParticipants))
	mux.HandleFunc("/calls/session", middleware.VerifyToken(callController.Session))
	mux.HandleFunc("/ws", middleware.VerifyToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println("websocket request")
		controllers.HandleWebSocket(h, w, r)
	})))
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		log.Println("Register User")
		controllers.RegisterUser(userCollection, w, r)
	})
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		log.Println("Login User")
		controllers.Login(userCollection, w, r)
	})
	mux.HandleFunc("/checkavailable", func(w http.ResponseWriter, r *http.Request) {
		log.Println("Username  availability check")
		controllers.CheckUsernameAvailability(userCollection, w, r)
	})
	mux.HandleFunc("/conversations", middleware.VerifyToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println("Fetching Conversations")
		controllers.GetConversations(msgcollection, w, r)
	})))
	mux.HandleFunc("/messages", middleware.VerifyToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println("Fetching Messages")
		controllers.HandleGetMessagesMongo(msgcollection, w, r)
	})))
	mux.HandleFunc("/users/search", middleware.VerifyToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println("Search User")
		controllers.SearchUser(userCollection, w, r)
	})))
	mux.HandleFunc("/LoginStatus", controllers.CheckLogin)
	mux.HandleFunc("/Logout", middleware.VerifyToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Println("Logout User")
		controllers.LogoutUser(w, r)
	})))
	err := http.ListenAndServe(os.Getenv("PORT"), middleware.EnableCORS(mux))
	if err != nil {
		log.Fatal("Error starting the server:", err)
	}
}

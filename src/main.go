package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"viral-game-network/src/auth"
	"viral-game-network/src/database"
	"viral-game-network/src/database/repository"
	"viral-game-network/src/job"
	"viral-game-network/src/k8"
	"viral-game-network/src/serverworker"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/static"
	"github.com/gofiber/template/pug/v3"
)

func main() {
	if err := auth.ValidateSigningKey(); err != nil {
		log.Fatal(err)
	}
	if err := database.Connect(os.Getenv("STORE_ENDPOINT"), os.Getenv("STORE_DATABASE"), "vgn", os.Getenv("STORE_USERNAME"), os.Getenv("STORE_PASSWORD")); err != nil {
		log.Fatal(err)
	}
	defer database.Close()
	if err := k8.Initialize(); err != nil {
		log.Printf("Kubernetes unavailable: %v", err)
	}
	cmd := os.Getenv("VNET_JOB_NAME")
	// Start app in env
	log.Println("Starting VGN", cmd)
	if cmd == serverworker.JobName {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := serverworker.Main(ctx); err != nil {
			log.Fatalf("server worker: %v", err)
		}
	} else if cmd != "" {
		ServeCMD(cmd)
	} else {
		ServeApp()
	}
}

func NewApp(viewsDir, publicDir string) *fiber.App {
	// Create a new engine
	engine := pug.New(viewsDir, ".pug")
	engine.Reload(true)
	engine.AddFunc("equals", func(a any, b any) bool {
		return a == b
	})
	engine.AddFunc("strip", func(haystack string, needle string) string {
		return strings.ReplaceAll(haystack, needle, "")
	})
	// Behind a proxy every request comes from its address: the rate limits need the client's, which only a listed proxy may tell.
	proxies := splitList(os.Getenv("VNET_TRUSTED_PROXIES"))
	proxyHeader := ""
	if len(proxies) > 0 {
		proxyHeader = fiber.HeaderXForwardedFor
	}
	// Create a new Fiber app
	app := fiber.New(fiber.Config{
		CaseSensitive:     true,
		StrictRouting:     false,
		ServerHeader:      "VGN",
		AppName:           os.Getenv("VNET_NAME"),
		Views:             engine,
		ViewsLayout:       "base",
		PassLocalsToViews: true,

		TrustProxy:         len(proxies) > 0,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: proxies},
		ProxyHeader:        proxyHeader,
		EnableIPValidation: len(proxies) > 0,
	})

	// Serve static files from the public folder
	app.Use("/", static.New(publicDir))
	// Register routes
	serve_routes(app)
	return app
}

func ServeApp() {
	// bootstrap the application
	if err := bootstrap(map[string]string{
		"appKey":        os.Getenv("VNET_KEY"),
		"appName":       os.Getenv("VNET_NAME"),
		"adminUsername": os.Getenv("APP_ADMIN_USERNAME"),
		"adminPassword": os.Getenv("APP_ADMIN_PASSWORD"),
	}); err != nil {
		log.Fatal(err)
	}
	go forgetIdleGuests()
	app := NewApp("./views", "./public")
	log.Fatal(app.Listen(":" + os.Getenv("VNET_PORT")))
}

// forgetIdleGuests deletes players nobody has been for VNET_GUEST_DAYS (30), hourly.
// Every web process may: a player is deleted once.
func forgetIdleGuests() {
	days, err := strconv.Atoi(os.Getenv("VNET_GUEST_DAYS"))
	if err != nil || days < 1 {
		days = 30
	}
	for ; ; time.Sleep(time.Hour) {
		for {
			gone, err := repository.DeleteIdleGuests(time.Duration(days) * 24 * time.Hour)
			if err != nil {
				log.Printf("[guests]ERROR: %v", err)
			}
			if gone > 0 {
				log.Printf("[guests]: %d idle for %d days deleted", gone, days)
			}
			if gone < 1000 {
				break
			}
		}
	}
}

func ServeCMD(name string) {
	// Start the job
	entries := job.Stack()

	var selected *job.Entry
	for i := range entries {
		if entries[i].Name == name {
			selected = &entries[i]
			break
		}
	}
	if selected == nil {
		log.Fatalf("No job with name %q found", name)
	}
	selected.Func()
}

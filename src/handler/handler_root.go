package handler

import (
	"viral-game-network/src/database"

	"github.com/gofiber/fiber/v3"
)

func Handle_Root(c fiber.Ctx) error {
	return c.SendString("viral-game-network")
}

// Handle_Health: the process runs. It says nothing of the store, which a restart of this
// process does not bring back.
func Handle_Health(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"status": "success"})
}

// Handle_Ready: the store answers too; without it the service can do nothing.
func Handle_Ready(c fiber.Ctx) error {
	if err := database.Ping(); err != nil {
		return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"status": "error", "message": "the store does not answer"})
	}
	return c.JSON(fiber.Map{"status": "success"})
}

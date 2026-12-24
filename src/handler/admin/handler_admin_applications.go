package handler_admin

import (
	"errors"
	"fmt"
	"math"
	"viral-game-network/src/database/repository"
	dbtype "viral-game-network/src/database/type"
	"viral-game-network/src/k8"
	form_builder "viral-game-network/src/utils/form_builder"
	"viral-game-network/src/utils/pagination"
	struct_merge "viral-game-network/src/utils/struct_merge"

	"github.com/gofiber/fiber/v3"
)

func Handle_Applications(c fiber.Ctx) error {
	search := c.Query("search", "")
	perPage := 15
	curPage, err := pagination.Page(c.Query("page", "1"), perPage)
	if err != nil {
		return fiber.ErrBadRequest
	}
	apps, total, err := repository.AllApplication(perPage, curPage, search)
	if err != nil {
		return fiber.NewError(fiber.StatusInternalServerError, "Could not load applications")
	}

	return c.Render("admin/applications", fiber.Map{
		"apps":   apps,
		"total":  total,
		"pages":  int(math.Ceil(float64(total) / float64(perPage))),
		"paged":  curPage,
		"search": search,
	})
}

// applicationForm is the generated form with the choices of its fields.
func applicationForm(action, mode string, application dbtype.Application, title string) *form_builder.Form {
	form, _ := form_builder.GenerateForm("POST", action, mode, application, title, title)
	form.Confirm = "Save Application Config?"
	for i := range form.Fields {
		if form.Fields[i].Name == "server_mode" {
			form.Fields[i].Options = dbtype.ServerModes
			if form.Fields[i].Value == "" {
				form.Fields[i].Value = dbtype.ServerModeNone
			}
		}
	}
	return form
}

// checkServerSettings refuses what no server could be made from.
func checkServerSettings(application *dbtype.Application) error {
	switch application.Server_Mode {
	case "", dbtype.ServerModeNone, dbtype.ServerModeDedicated:
	default:
		return fmt.Errorf("unknown server mode %q", application.Server_Mode)
	}
	_, err := k8.ServerResources(application.Server_Cpu, application.Server_Memory)
	return err
}

func Handle_Applications_Create_View(c fiber.Ctx) error {
	form := applicationForm("/admin/application", "create", dbtype.Application{}, "Create Application")

	return c.Render("admin/applications", fiber.Map{
		"form": form,
	})
}

func Handle_Applications_Create_Crud(c fiber.Ctx) error {
	dto := new(dbtype.Application)
	if err := c.Bind().Body(dto); err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Create: Failed %s", err),
		})
	}

	err := checkServerSettings(dto)
	var app *dbtype.Application
	if err == nil {
		app, err = repository.PutApplication(dto)
	}
	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Create: Failed %s", err),
		})
	}

	repository.PutSystemEvent(&dbtype.SystemEvent{
		Severity:   "info",
		Message:    fmt.Sprintf("Application Create: Success %s", app.Guid),
		Ref_Source: "system",
	})

	return c.JSON(fiber.Map{
		"status":  "success",
		"message": fmt.Sprintf("Application Create: Success %s", app.Guid),
	})
}

func Handle_Applications_Update_View(c fiber.Ctx) error {
	id := c.Params("id")

	application, err := repository.GetApplication(id)
	if err != nil || application == nil {
		return c.Redirect().Status(fiber.StatusFound).To("/admin/applications")
	}

	form := applicationForm("/admin/application/"+application.ID.String(), "update", *application, "Update Application")

	return c.Render("admin/applications", fiber.Map{
		"form": form,
	})
}

func Handle_Applications_Update_Crud(c fiber.Ctx) error {
	id := c.Params("id")

	dto := new(dbtype.Application)
	if err := c.Bind().Body(dto); err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Update: Failed %s", err),
		})
	}

	// Fetch application
	application, err := repository.GetApplication(id)
	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Update: Failed %s", err),
		})
	}

	// Prop Merge
	dto.ID = application.ID
	dto.Date_Created = application.Date_Created

	if err := struct_merge.Merge[dbtype.Application](application, dto); err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Update: Failed %s", err),
		})
	}
	// Set
	if err = checkServerSettings(application); err == nil {
		_, err = repository.SetApplication(application.ID.String(), application)
	}
	if err != nil {
		c.Status(fiber.StatusBadRequest)
		return c.JSON(fiber.Map{
			"status":  "error",
			"message": fmt.Sprintf("Application Update: Failed %s", err),
		})
	}

	repository.PutSystemEvent(&dbtype.SystemEvent{
		Severity:   "info",
		Message:    fmt.Sprintf("Application Update: Success %s", application.Name),
		Ref_Source: "system",
	})

	return c.JSON(fiber.Map{
		"status":  "success",
		"message": fmt.Sprintf("Application Update: Success %s", application.Name),
	})
}

func Handle_Applications_Delete_Crud(c fiber.Ctx) error {
	application, err := repository.GetApplication(c.Params("id"))
	if err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"status": "error", "message": "Application lookup failed"})
	}
	if application == nil {
		return fiber.ErrNotFound
	}
	if err := repository.DelApplication(application.ModelID(), application); err != nil {
		status := fiber.StatusInternalServerError
		if errors.Is(err, repository.ErrApplicationInUse) {
			status = fiber.StatusConflict
		}
		return c.Status(status).JSON(fiber.Map{"status": "error", "message": err.Error()})
	}
	return c.JSON(fiber.Map{"status": "success", "message": "Application deleted", "redirect": "/admin/applications"})
}

package executor

// Template-admission formats (Phase 4F port, ALN-63). Each is the composition
// drain line, 31 or its asset-scoped form 35, plus the template admission
// tables of template_admission.go, and each has a receipt-conflict
// promotion. They are explicit constants registered in
// docs/releases/format-registry.md, rows of drainFormats looked up and never
// computed by offset. They are not the numbers research uses for the same
// protocol (research 122 and 123), and the line has no admission log.
const (
	templateAdmissionSchema               = 57
	templateAdmissionConflictSchema       = 58
	scopedTemplateAdmissionSchema         = 59
	scopedTemplateAdmissionConflictSchema = 60
)

// The registered block is 57-60; keep every assigned number inside it.
const _ = uint(templateAdmissionSchema - 57)
const _ = uint(60 - scopedTemplateAdmissionConflictSchema)

func isTemplateAdmissionFormat(stored int) bool {
	switch stored {
	case templateAdmissionSchema, templateAdmissionConflictSchema, scopedTemplateAdmissionSchema, scopedTemplateAdmissionConflictSchema:
		return true
	}
	return false
}

// templateAdmissionCreationFormat is the number a new template-admission
// store starts with.
func templateAdmissionCreationFormat(scoped bool) int {
	if scoped {
		return scopedTemplateAdmissionSchema
	}
	return templateAdmissionSchema
}

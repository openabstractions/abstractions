package main

// registrationReasons holds every reason word a Register, Update or Remove
// answer carries, each with one sentence that says what the developer does.
// The documentation of Change in applications.thrift lists the same words
// with the same sentences.
var registrationReasons = map[string]string{
	"asks":                          "The question service is not running; register again once OpenAbstractions has started fully.",
	"capacity":                      "The account holds the most registrations it keeps; the person removes an app before this one registers.",
	"changed":                       "The program's image, manifest or name changed while the person was asked; register again from the current copy.",
	"declaration":                   "The new manifest drops a declaration that limited who may call a command; the person keeps this revision in the Panel.",
	"identity":                      "The program's signer, image or title differs from the copy the person kept; the person connects the new copy in the Panel.",
	"image_unread":                  "The program's image could not be read before the call ended; register again with more time.",
	"installer_expectation_expired": "The installer's expected revision is past its time; run the installer again.",
	"manifest":                      "The embedded manifest does not decode or breaks its rules; fix it with openabstractions app check.",
	"manifest:request:looser":       "The manifest asks for wider requests than its earlier revision; ask for the same or narrower requests.",
	"manifest_owner":                "The registration store is not open yet; register again once OpenAbstractions has started fully.",
	"message_binding":               "The app's message inbox could not be bound; register again.",
	"name":                          "Another app holds the name, or the person blocked it for this app; pick another name.",
	"name_pending":                  "The person is asked whether to connect this app; register again after the person allows it.",
	"name_unread":                   "The installed integration's name is not read yet; register again shortly.",
	"panel":                         "The embedded Panel manifest does not decode or names another app; fix the Panel manifest.",
	"persistence":                   "The registration could not be saved; register again.",
	"program":                       "Another copy of the program holds this registration; register from that copy or let the person move it.",
	"protected_name":                "The name belongs to an OpenAbstractions integration and the program is not its trusted image; pick another name.",
	"removed":                       "The person removed this app; it registers again after the person connects it in the Panel.",
	"removing":                      "The registration is being removed; register again after the removal finishes.",
	"revision":                      "The expected revision is stale; read the registration again and send its current revision.",
	"revision_or_persistence":       "The registration changed or could not be saved; read it again and repeat the call.",
	"script_host":                   "The program is a shared script host such as an interpreter; register the app's own program.",
	"shared_gateway":                "The program is OpenAbstractions' shared gateway, which registers as no app; register the app's own program.",
	"signed_source":                 "The program image has no trusted signature or changed after it was read; sign the program and register from its installed copy.",
	"source":                        "The caller may not register or change this app; the app registers itself, or an operator program does it.",
	"state":                         "The requested state is not one the call accepts or the entry's state does not allow the change; read the registration and send a valid state.",
	"unconfirmed":                   "Another registration of the same program waits for the person's answer; register again after the person answers.",
	"unsigned_source":               "An operator program may not register an unsigned program; the unsigned program registers itself.",
}

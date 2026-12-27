package mail

import "strings"

// Test is the mail that tests the settings.
const Test = "yggdrasil/test"

const alertMail = "yggdrasil/alert"

// Text is a subject and a plain text with their variables.
type Text struct{ Subject, Text string }

type builtin struct {
	required []string
	texts    map[string]Text // by language: en, nl, de, fr
}

// builtins says, for each mail, what must appear in it and what is sent when its
// template cannot be used.
var builtins = map[string]builtin{
	"draupnir/signin_code": {[]string{"code"}, map[string]Text{
		"en": {"Your sign-in code", "Your code to sign in to {{client_name}} at {{brand_name}} is {{code}}\n\nIf you did not ask for it, ignore this message."},
		"nl": {"Uw inlogcode", "Uw code om in te loggen bij {{client_name}} via {{brand_name}} is {{code}}\n\nHebt u hier niet om gevraagd, negeer dan dit bericht."},
		"de": {"Ihr Anmeldecode", "Ihr Code für die Anmeldung bei {{client_name}} über {{brand_name}} lautet {{code}}\n\nWenn Sie ihn nicht angefordert haben, ignorieren Sie diese Nachricht."},
		"fr": {"Votre code de connexion", "Votre code pour vous connecter à {{client_name}} sur {{brand_name}} est {{code}}\n\nSi vous ne l'avez pas demandé, ignorez ce message."},
	}},
	"draupnir/verify_email": {[]string{"link"}, map[string]Text{
		"en": {"Confirm your email address", "Open this link to confirm your email address for {{brand_name}}:\n\n{{link}}"},
		"nl": {"Bevestig uw e-mailadres", "Open deze link om uw e-mailadres voor {{brand_name}} te bevestigen:\n\n{{link}}"},
		"de": {"Bestätigen Sie Ihre E-Mail-Adresse", "Öffnen Sie diesen Link, um Ihre E-Mail-Adresse für {{brand_name}} zu bestätigen:\n\n{{link}}"},
		"fr": {"Confirmez votre adresse e-mail", "Ouvrez ce lien pour confirmer votre adresse e-mail pour {{brand_name}} :\n\n{{link}}"},
	}},
	"draupnir/reset_password": {[]string{"link"}, map[string]Text{
		"en": {"Reset your password", "Open this link to choose a new password for {{brand_name}}:\n\n{{link}}\n\nIf you did not ask for it, ignore this message."},
		"nl": {"Stel uw wachtwoord opnieuw in", "Open deze link om een nieuw wachtwoord voor {{brand_name}} te kiezen:\n\n{{link}}\n\nHebt u hier niet om gevraagd, negeer dan dit bericht."},
		"de": {"Setzen Sie Ihr Passwort zurück", "Öffnen Sie diesen Link, um ein neues Passwort für {{brand_name}} zu wählen:\n\n{{link}}\n\nWenn Sie das nicht angefordert haben, ignorieren Sie diese Nachricht."},
		"fr": {"Réinitialisez votre mot de passe", "Ouvrez ce lien pour choisir un nouveau mot de passe pour {{brand_name}} :\n\n{{link}}\n\nSi vous ne l'avez pas demandé, ignorez ce message."},
	}},
	"draupnir/account_changed": {[]string{"what"}, map[string]Text{
		"en": {"Your account was changed", "This was changed in your account at {{brand_name}}: {{what}}\n\nIf it was not you, contact your administrator."},
		"nl": {"Uw account is gewijzigd", "Dit is gewijzigd in uw account bij {{brand_name}}: {{what}}\n\nWas u dit niet, neem dan contact op met uw beheerder."},
		"de": {"Ihr Konto wurde geändert", "Dies wurde in Ihrem Konto bei {{brand_name}} geändert: {{what}}\n\nWenn Sie das nicht waren, wenden Sie sich an Ihren Administrator."},
		"fr": {"Votre compte a été modifié", "Voici ce qui a changé dans votre compte sur {{brand_name}} : {{what}}\n\nSi ce n'était pas vous, contactez votre administrateur."},
	}},
	"draupnir/invite_user": {[]string{"link"}, map[string]Text{
		"en": {"You are invited", "You are invited to {{brand_name}}. Open this link to register:\n\n{{link}}"},
		"nl": {"U bent uitgenodigd", "U bent uitgenodigd voor {{brand_name}}. Open deze link om u te registreren:\n\n{{link}}"},
		"de": {"Sie sind eingeladen", "Sie sind zu {{brand_name}} eingeladen. Öffnen Sie diesen Link, um sich zu registrieren:\n\n{{link}}"},
		"fr": {"Vous êtes invité", "Vous êtes invité à rejoindre {{brand_name}}. Ouvrez ce lien pour vous inscrire :\n\n{{link}}"},
	}},
	"draupnir/access_request": {[]string{"link"}, map[string]Text{
		"en": {"A request to see your data", "A member of {{brand_name}} asks to see your data. Open this link to answer:\n\n{{link}}"},
		"nl": {"Een verzoek om uw gegevens te zien", "Een lid van {{brand_name}} vraagt uw gegevens te mogen zien. Open deze link om te antwoorden:\n\n{{link}}"},
		"de": {"Anfrage zur Einsicht in Ihre Daten", "Ein Mitglied von {{brand_name}} möchte Ihre Daten einsehen. Öffnen Sie diesen Link, um zu antworten:\n\n{{link}}"},
		"fr": {"Une demande d'accès à vos données", "Un membre de {{brand_name}} demande à voir vos données. Ouvrez ce lien pour répondre :\n\n{{link}}"},
	}},
	"yggdrasil/invite_member": {[]string{"link", "role"}, map[string]Text{
		"en": {"You are invited to the console", "You are invited to {{brand_name}} with the role {{role}}. Open this link to accept:\n\n{{link}}"},
		"nl": {"U bent uitgenodigd voor de console", "U bent uitgenodigd voor {{brand_name}} met de rol {{role}}. Open deze link om te accepteren:\n\n{{link}}"},
		"de": {"Sie sind zur Konsole eingeladen", "Sie sind zu {{brand_name}} mit der Rolle {{role}} eingeladen. Öffnen Sie diesen Link, um anzunehmen:\n\n{{link}}"},
		"fr": {"Vous êtes invité à la console", "Vous êtes invité à rejoindre {{brand_name}} avec le rôle {{role}}. Ouvrez ce lien pour accepter :\n\n{{link}}"},
	}},
	// In English only, so that the frame and the sentences for the values are in one language.
	"yggdrasil/alert": {[]string{"alert_key", "link"}, map[string]Text{
		"en": {"Alert: {{alert_key}}", "{{brand_name}} raised an alert.\n\n{{alert_key}}\n\nSeverity: {{severity}}\n" +
			"Began: {{started_at}}\nAbout: {{about}}\nAmount: {{amount}}\nLimit: {{limit}}\n\nSee:\n\n{{link}}"},
	}},
	Test: {nil, map[string]Text{
		"en": {"Test of the mail settings", "This message was sent to test the mail settings of your installation. There is nothing you have to do."},
		"nl": {"Test van de e-mailinstellingen", "Dit bericht is verstuurd om de e-mailinstellingen van uw installatie te testen. U hoeft niets te doen."},
		"de": {"Test der E-Mail-Einstellungen", "Diese Nachricht wurde gesendet, um die E-Mail-Einstellungen Ihrer Installation zu testen. Sie müssen nichts tun."},
		"fr": {"Test des paramètres de messagerie", "Ce message a été envoyé pour tester les paramètres de messagerie de votre installation. Vous n'avez rien à faire."},
	}},
}

// builtinWords are the sentences the built-in texts have for values, so that a mail can be read without a front
// end. A key of an alert that is not here, such as that of a rule a member made, stays as it is.
var builtinWords = map[string]words{
	alertMail: {
		"alert_key": {
			"huginn.ceiling.warn":       "A spending ceiling is nearly reached.",
			"huginn.ceiling.reached":    "A spending ceiling is reached. Calls under it are refused.",
			"huginn.route.unhealthy":    "A route to a model is failing.",
			"huginn.model.unavailable":  "A model is not available.",
			"huginn.provider.auth":      "A provider refused its key.",
			"huginn.price.missing":      "A model has no price, so its use is not counted in money.",
			"huginn.catalogue.large":    "The catalogue of models has grown large.",
			"huginn.meter.rebuilding":   "The usage counts are being rebuilt.",
			"saga.evals.budget":         "Judges and experiments reached their spending ceiling.",
			"saga.ingest.behind":        "The record of traces is behind.",
			"saga.ingest.dropped":       "Some traces were dropped.",
			"odin.mail.template_broken": "A mail template is broken. A plain text was sent instead.",
			"odin.webhook.disabled":     "A webhook was switched off.",
		},
		"severity": {"info": "For information", "warning": "Warning", "critical": "Critical"},
	},
}

// Builtin is the built-in text of a mail in the language of tag, or else in English.
func Builtin(name, tag string) Text {
	texts := builtins[name].texts
	primary, _, _ := strings.Cut(strings.ToLower(tag), "-")
	if t, ok := texts[primary]; ok {
		return t
	}
	return texts["en"]
}

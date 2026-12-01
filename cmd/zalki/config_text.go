package main

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/config"
)

// The words of zalki config show, set and unset. --json keeps the data as it
// was; the failures use the common Failed/Next lines.

// restartNext is the one next step after a setting changed.
const restartNext = "restart or reconnect running clients so they use it."

// configRow is one setting of config show as text.
type configRow struct{ key, value, source string }

// sourceWords says where a value comes from: the default, the config file, a
// flag or an environment variable.
func sourceWords(source, origin string) string {
	switch source {
	case "file":
		return "config file"
	case "flag":
		return "flag " + origin
	case "env":
		return "environment " + origin
	}
	if strings.Contains(origin, "derived from state_dir") {
		return "default, inside the state folder"
	}
	return "default"
}

// settingRows lists every setting of the show output, in the order of the
// output: each group of Settings holds config.Value fields, and each of them is
// a row named group.key by its JSON names. Reading the struct means a new
// setting cannot be left out of the words.
func settingRows(output configShowOutput) []configRow {
	var rows []configRow
	groups := reflect.ValueOf(output.Settings)
	for i := range groups.NumField() {
		group, name := groups.Field(i), jsonName(groups.Type().Field(i))
		for j := range group.NumField() {
			field := group.Field(j)
			if field.Kind() != reflect.Struct || field.FieldByName("Source").Kind() != reflect.String {
				continue
			}
			rows = append(rows, configRow{
				key:    name + "." + jsonName(group.Type().Field(j)),
				value:  fmt.Sprint(field.FieldByName("Value").Interface()),
				source: sourceWords(field.FieldByName("Source").String(), field.FieldByName("Origin").String()),
			})
		}
	}
	return rows
}

func jsonName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return name
}

// printConfigShow is the words form of zalki config show.
func printConfigShow(cmd *cobra.Command, output configShowOutput) error {
	out := cmd.OutOrStdout()
	configNote := sourceWords(output.Paths.ConfigFile.Source, output.Paths.ConfigFile.Origin)
	if !output.FileExists {
		configNote += ", not created yet"
	}
	stateNote := sourceWords(output.Paths.StateDir.Source, output.Paths.StateDir.Origin)
	if _, err := fmt.Fprintf(out, "Config file: %s (%s)\nState folder: %s (%s)\n\n", plainText(output.Paths.ConfigFile.Value), configNote, plainText(output.Paths.StateDir.Value), stateNote); err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, row := range settingRows(output) {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\n", row.key, plainText(row.value), row.source)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if output.Settings.Codex.AllowQueueFallback.Value {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s Queue fallback is on: %s\n", markText(cmd.ErrOrStderr(), markNote), output.Settings.Codex.QueueFallbackExposure)
	}
	_, err := fmt.Fprint(out, "\nChange one with: zalki config set KEY VALUE\n")
	return err
}

// configFailure turns a config error into the two Failed/Next lines. An error
// that is not a problem with a setting is returned as it is. edit says that the
// command was an attempt to change a setting.
func configFailure(err error, edit bool) error {
	var setting *config.SettingError
	if !errors.As(err, &setting) {
		return err
	}
	switch {
	case len(setting.ValidKeys) > 0:
		return failure(fmt.Sprintf("Zalki has no setting named %s.", plainText(setting.Key)), "use one of: "+strings.Join(setting.ValidKeys, ", ")+".", err)
	case setting.Key == "":
		return failure(fmt.Sprintf("the config file cannot be read: %s at line %d.", setting.Problem, setting.Line), "fix "+plainText(setting.File)+", then run the command again.", err)
	case edit:
		return failure(fmt.Sprintf("%s was not changed: %s.", setting.Key, setting.Problem), sentence(setting.Fix), err)
	}
	return failure(fmt.Sprintf("the setting %s cannot be used: %s.", setting.Key, setting.Problem), sentence(setting.Fix), err)
}

// sentence turns a hint such as "Use a number" into the text of a Next line:
// the first letter in lower case and a full stop at the end.
func sentence(hint string) string {
	if hint == "" {
		return "zalki config show lists the settings."
	}
	runes := []rune(hint)
	runes[0] = unicode.ToLower(runes[0])
	text := string(runes)
	if !strings.HasSuffix(text, ".") {
		text += "."
	}
	return text
}

// settingValue is a value as the words show it.
func settingValue(value any) string { return plainText(fmt.Sprint(value)) }

// printConfigSet is the words form of zalki config set.
func printConfigSet(out, errOut io.Writer, before, after configEditResult, written string) error {
	switch {
	case after.Source != "file":
		_, err := fmt.Fprintf(out, "Done: %s is %s in the config file, but %s sets %s for this command.\nNext: %s\n", after.Key, plainText(written), overrideName(after), settingValue(after.Value), restartNext)
		return err
	case before.Source == "file" && fmt.Sprint(before.Value) == fmt.Sprint(after.Value):
		_, err := fmt.Fprintf(out, "%s is already %s. Nothing changed.\n", after.Key, settingValue(after.Value))
		return err
	}
	if after.Exposure != "" && after.Value == true {
		_, _ = fmt.Fprintf(errOut, "%s Queue fallback is on: %s\n", markText(errOut, markNote), after.Exposure)
	}
	_, err := fmt.Fprintf(out, "Done: %s is now %s (config file).\nNext: %s\n", after.Key, settingValue(after.Value), restartNext)
	return err
}

// printConfigUnset is the words form of zalki config unset.
func printConfigUnset(out io.Writer, before, after configEditResult) error {
	switch {
	case after.Source == "flag" || after.Source == "env":
		_, err := fmt.Fprintf(out, "Done: %s is unset in the config file. %s still sets it to %s for this command.\nNext: %s\n", after.Key, overrideName(after), settingValue(after.Value), restartNext)
		return err
	case before.Source != "file":
		_, err := fmt.Fprintf(out, "%s has no setting in the config file. Nothing changed.\n", after.Key)
		return err
	}
	_, err := fmt.Fprintf(out, "Done: %s is back to its default, %s.\nNext: %s\n", after.Key, settingValue(after.Value), restartNext)
	return err
}

// overrideName names the flag or variable that overrides a setting.
func overrideName(result configEditResult) string { return result.Origin }

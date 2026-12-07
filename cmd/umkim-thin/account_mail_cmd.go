package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rborso/umkim-thin/internal/accountmail"
)

func accountMailCmd(args []string) error {
	if len(args) == 0 || wantsHelp(args) {
		fmt.Println("usage: umkim-thin account-mail status | test [--to ADDRESS]")
		fmt.Println("Without --to, test uses the console's mounted configuration and its fixed test recipient.")
		fmt.Println("Reads UMKIM_THIN_SMTP_ADDRESS, UMKIM_THIN_SMTP_FROM and the credential files specified by")
		fmt.Println("UMKIM_THIN_SMTP_USERNAME_FILE and UMKIM_THIN_SMTP_PASSWORD_FILE. Does not enable email recovery.")
		return nil
	}
	if args[0] == "status" && len(args) == 1 {
		delivery, err := loadConsoleMail(consoleMailConfigPath)
		if err != nil {
			return err
		}
		fmt.Printf("SMTP configured: sender %s; test recipient %s\n", delivery.from, delivery.to)
		return nil
	}
	if args[0] != "test" {
		return fmt.Errorf("unknown account-mail command; use account-mail --help")
	}
	flags := flag.NewFlagSet("account-mail test", flag.ContinueOnError)
	to := flags.String("to", "", "operator's test recipient address")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("usage: umkim-thin account-mail test [--to ADDRESS]")
	}
	if *to == "" {
		delivery, err := loadConsoleMail(consoleMailConfigPath)
		if err != nil {
			return err
		}
		return runAccountMailTest(delivery.sender, delivery.to)
	}
	username, err := readSMTPCredential("UMKIM_THIN_SMTP_USERNAME_FILE")
	if err != nil {
		return err
	}
	password, err := readSMTPCredential("UMKIM_THIN_SMTP_PASSWORD_FILE")
	if err != nil {
		return err
	}
	sender, err := accountmail.NewSMTP(accountmail.Config{
		Address:  os.Getenv("UMKIM_THIN_SMTP_ADDRESS"),
		From:     os.Getenv("UMKIM_THIN_SMTP_FROM"),
		Username: username, Password: password,
	})
	if err != nil {
		return err
	}
	return runAccountMailTest(sender, *to)
}

func runAccountMailTest(sender accountmail.Sender, to string) error {
	if err := sendAccountMailTest(context.Background(), sender, to); err != nil {
		return err
	}
	fmt.Println("SMTP server accepted the test message. Check the recipient's inbox or spam folder.")
	return nil
}

func readSMTPCredential(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("%s must name a credential file", variable)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot open the credential file specified by %s", variable)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4099))
	if err != nil || len(data) > 4098 {
		return "", fmt.Errorf("cannot read the credential file specified by %s", variable)
	}
	// Allow one trailing LF (or CRLF) from a text editor, not arbitrary trimming
	// that might silently alter an otherwise valid credential.
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
}

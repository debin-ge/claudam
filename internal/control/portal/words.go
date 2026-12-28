package portal

import "regexp"

var meridianWord = regexp.MustCompile(`(?i)meridian`)

// UserWords is a text of the operator's as the portal shows it: the pages
// never say Meridian, they say AI服务 (08 rule 1.29). It is for the names
// and descriptions of install items and the notes of ports.
func UserWords(s string) string { return meridianWord.ReplaceAllString(s, "AI服务") }

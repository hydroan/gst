package i18n

import (
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTranslateAnswersInTheLanguageInUse(t *testing.T) {
	openRegistration(t)
	Register(Chinese, map[string]string{"the sample is busy": "样本正忙"})

	require.Equal(t, English, Language())
	require.Equal(t, "the sample is busy", Translate("the sample is busy"), "English until a language is set")

	answerIn(t, Chinese)
	require.Equal(t, Chinese, Language())
	require.Equal(t, "样本正忙", Translate("the sample is busy"))
	require.Equal(t, "the sample is idle", Translate("the sample is idle"), "a sentence no translation is registered for")
	require.Equal(t, "样本不存在", Translate("样本不存在"), "a sentence written in the language of its readers")

	require.NoError(t, SetLanguage(English))
	require.Equal(t, English, Language())
	require.Equal(t, "the sample is busy", Translate("the sample is busy"))
}

func TestRegisterAddsToTheTranslationsOfALanguage(t *testing.T) {
	t.Run("a translation registered once the language is set is refused", func(t *testing.T) {
		openRegistration(t)
		answerIn(t, Chinese)
		require.PanicsWithValue(t, "i18n: Register after SetLanguage; register translations in package init functions", func() {
			Register(Chinese, map[string]string{"the sample is late": "样本已迟到"})
		})
		require.Equal(t, "the sample is late", Translate("the sample is late"))
	})

	t.Run("packages registering one sentence with one translation agree", func(t *testing.T) {
		openRegistration(t)
		Register(Chinese, map[string]string{"the sample is shared": "样本已共享"})
		require.NotPanics(t, func() {
			Register(Chinese, map[string]string{"the sample is shared": "样本已共享"})
		})
	})

	t.Run("a sentence registered with another translation", func(t *testing.T) {
		openRegistration(t)
		Register(Chinese, map[string]string{"the sample is taken": "样本已被占用"})
		require.PanicsWithValue(t, `i18n: Register of "the sample is taken" into zh as "样本被占用"; it is registered as "样本已被占用"`, func() {
			Register(Chinese, map[string]string{"the sample is taken": "样本被占用"})
		})
		answerIn(t, Chinese)
		require.Equal(t, "样本已被占用", Translate("the sample is taken"))
	})

	t.Run("an empty translation", func(t *testing.T) {
		openRegistration(t)
		require.PanicsWithValue(t, `i18n: Register of "the sample is blank" into zh with an empty translation`, func() {
			Register(Chinese, map[string]string{"the sample is blank": ""})
		})
	})

	t.Run("the language the sentences are written in", func(t *testing.T) {
		require.PanicsWithValue(t, `i18n: Register of translations into "en"; a sentence is translated into one of: `+translatedInto(), func() {
			Register(English, map[string]string{"the sample is plain": "the sample is plain"})
		})
	})

	t.Run("a language the framework does not speak", func(t *testing.T) {
		require.PanicsWithValue(t, `i18n: Register of translations into "fr"; a sentence is translated into one of: `+translatedInto(), func() {
			Register("fr", map[string]string{"the sample is new": "l'échantillon est nouveau"})
		})
	})
}

func TestSetLanguageChoosesTheLanguageATagNames(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, SetLanguage(English)) })

	for _, tc := range []struct {
		tag  string
		want string
	}{
		{tag: "zh", want: Chinese},
		{tag: "zh-CN", want: Chinese},
		{tag: "zh_CN", want: Chinese},
		{tag: "ZH-cn", want: Chinese},
		{tag: "zh-Hans", want: Chinese},
		{tag: "zh_Hans", want: Chinese},
		{tag: "zh-Hans-CN", want: Chinese},
		{tag: "zh-SG", want: Chinese},
		{tag: "zh-TW", want: TraditionalChinese},
		{tag: "zh_TW", want: TraditionalChinese},
		{tag: "zh-Hant", want: TraditionalChinese},
		{tag: "zh_Hant", want: TraditionalChinese},
		{tag: "zh-Hant-TW", want: TraditionalChinese},
		{tag: "zh-HK", want: TraditionalChinese},
		{tag: "zh-MO", want: TraditionalChinese},
		{tag: "en", want: English},
		{tag: "EN", want: English},
		{tag: "en-US", want: English},
		{tag: "en_GB", want: English},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			require.NoError(t, SetLanguage(tc.tag))
			require.Equal(t, tc.want, Language())
		})
	}
}

func TestSetLanguageRefusesATagNamingNoLanguageSpoken(t *testing.T) {
	answerIn(t, Chinese)

	for _, tc := range []struct {
		name string
		tag  string
		want string
	}{
		{name: "another language", tag: "ja", want: `"ja" is no language the framework speaks: it speaks ` + spoken()},
		{name: "a language written like one spoken", tag: "yue", want: `"yue" is no language the framework speaks: it speaks ` + spoken()},
		{name: "no language determined", tag: "und", want: `"und" is no language the framework speaks: it speaks ` + spoken()},
		{name: "no tag", tag: "", want: `"" is not a language tag: language: tag is not well-formed`},
		{name: "the name of a language", tag: "中文", want: `"中文" is not a language tag: language: tag is not well-formed`},
		{name: "a subtag no language carries", tag: "xx", want: `"xx" is not a language tag: language: subtag "xx" is well-formed but unknown`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.EqualError(t, SetLanguage(tc.tag), tc.want)
			require.Equal(t, Chinese, Language(), "the language in use stays")
		})
	}
}

func TestLanguagesListsEnglishFirst(t *testing.T) {
	require.Equal(t, []string{English, Chinese, TraditionalChinese}, Languages())

	listed := Languages()
	listed[0] = "changed"
	require.Equal(t, English, Languages()[0], "the list handed out is the caller's own")
}

// answerIn sets the language the process answers in to the one tag names,
// for the rest of the test.
func answerIn(t *testing.T, tag string) {
	t.Helper()
	require.NoError(t, SetLanguage(tag))
	t.Cleanup(func() { require.NoError(t, SetLanguage(English)) })
}

// spoken lists the languages the framework speaks the way a refusal names
// them, and translatedInto the ones a sentence is translated into: the
// refusals are held to the list as it stands, which
// TestLanguagesListsEnglishFirst pins.
func spoken() string { return strings.Join(Languages(), ", ") }

func translatedInto() string { return strings.Join(Languages()[1:], ", ") }

// openRegistration opens the registration of translations for one test,
// whatever language an earlier one set, and puts the translations, the
// closing and the language in use back as the test found them.
func openRegistration(t *testing.T) {
	t.Helper()

	mu.Lock()
	kept, was, using := maps.Clone(registered), closed, inUse.Load()
	closed = false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		registered, closed = kept, was
		inUse.Store(using)
	})
}

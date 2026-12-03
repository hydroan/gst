// Package config loads the application configuration: the framework's own
// sections, held by App, and the sections a project adds with Register.
//
// # Resolution
//
// Every configuration key, the framework's own and those of a registered
// section alike, resolves in this priority, from highest to lowest:
//
//  1. Environment variables
//  2. The configuration file
//  3. Default values: the framework's own, and the "default" struct tags of
//     a registered section
//
// A key's environment variable is the key in upper case with its dots turned
// into underscores: server.port reads SERVER_PORT, logger.http_body.enabled
// reads LOGGER_HTTP_BODY_ENABLED, and the endpoint field of a registered
// Sample section reads SAMPLE_ENDPOINT. A key reads its variable whether or
// not the file mentions the key and whether or not it has a default. A
// variable set to an empty string, false or 0 takes effect like any other
// value: an empty string clears a string and zeroes a number, a bool or a
// list. A variable whose name maps to no key reads nothing and is not
// reported — one named like a section rather than a key, such as SERVER,
// included: a process shares its environment with everything else running
// in it, such as the variables a container platform injects.
//
// A registered type's section is its name in snake case: a SampleConfig type
// reads the [sample_config] section and the SAMPLE_CONFIG_ variables.
//
// # Failures
//
// Init fails, and the process with it, on configuration it cannot honor:
//
//   - A variable whose value does not decode into its key's type. The error
//     names the variable, its value and the key, such as a SERVER_PORT of
//     "tcp://10.0.0.1:8080" injected by a Kubernetes service link. A
//     duration or a map has no empty form, so an empty value fails too.
//   - A key in the file under a section of the framework's own configuration,
//     or under a registered section, that the section does not have, such as
//     leve under logger. The error names the section and the key.
//   - A registered section named like a section of the framework's own
//     configuration, such as a type named Mysql.
//   - Two types of different shapes registering the same section.
//     Registering the same type again is no conflict, and neither is a type
//     of the same shape as the one registered, see Register.
//   - A malformed "default" struct tag in a registered section.
//   - A registered section the Validate method of its type refuses, see
//     Register.
//
// Sections are registered before Init, from init functions: Init reports each
// registration it refuses once, and Register panics after Init, which has
// loaded every section it will.
//
// A section of the file that is neither one of the framework's own nor
// registered is not Init's to refuse: a tool reading a project's
// configuration links only part of the project. CheckUnknownSections refuses
// it, for a service to run right after Init.
package config

import (
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/creasty/defaults"
	"github.com/go-viper/mapstructure/v2"
	"github.com/spf13/viper"
	"github.com/stoewer/go-strcase"
	"go.uber.org/zap"
)

// Config is the framework's own configuration: one embedded struct per
// section, named by its mapstructure tag.
type Config struct {
	AppInfo       `json:"app" mapstructure:"app" ini:"app" yaml:"app"`
	Server        `json:"server" mapstructure:"server" ini:"server" yaml:"server"`
	GRPC          `json:"grpc" mapstructure:"grpc" ini:"grpc" yaml:"grpc"`
	Cache         `json:"cache" mapstructure:"cache" ini:"cache" yaml:"cache"`
	Auth          `json:"auth" mapstructure:"auth" ini:"auth" yaml:"auth"`
	Database      `json:"database" mapstructure:"database" ini:"database" yaml:"database"`
	Sqlite        `json:"sqlite" mapstructure:"sqlite" ini:"sqlite" yaml:"sqlite"`
	Postgres      `json:"postgres" mapstructure:"postgres" ini:"postgres" yaml:"postgres"`
	MySQL         `json:"mysql" mapstructure:"mysql" ini:"mysql" yaml:"mysql"`
	Clickhouse    `json:"clickhouse" mapstructure:"clickhouse" ini:"clickhouse" yaml:"clickhouse"`
	Redis         `json:"redis" mapstructure:"redis" ini:"redis" yaml:"redis"`
	OTEL          `json:"otel" mapstructure:"otel" ini:"otel" yaml:"otel"`
	Elasticsearch `json:"elasticsearch" mapstructure:"elasticsearch" ini:"elasticsearch" yaml:"elasticsearch"`
	Mongo         `json:"mongo" mapstructure:"mongo" ini:"mongo" yaml:"mongo"`
	Kafka         `json:"kafka" mapstructure:"kafka" ini:"kafka" yaml:"kafka"`
	Minio         `json:"minio" mapstructure:"minio" ini:"minio" yaml:"minio"`
	Logger        `json:"logger" mapstructure:"logger" ini:"logger" yaml:"logger"`
	Ldap          `json:"ldap" mapstructure:"ldap" ini:"ldap" yaml:"ldap"`
	Influxdb      `json:"influxdb" mapstructure:"influxdb" ini:"influxdb" yaml:"influxdb"`
	Mqtt          `json:"mqtt" mapstructure:"mqtt" ini:"mqtt" yaml:"mqtt"`
	Nats          `json:"nats" mapstructure:"nats" ini:"nats" yaml:"nats"`
	Etcd          `json:"etcd" mapstructure:"etcd" ini:"etcd" yaml:"etcd"`
	Cassandra     `json:"cassandra" mapstructure:"cassandra" ini:"cassandra" yaml:"cassandra"`
	Scylla        `json:"scylla" mapstructure:"scylla" ini:"scylla" yaml:"scylla"`
	RethinkDB     `json:"rethinkdb" mapstructure:"rethinkdb" ini:"rethinkdb" yaml:"rethinkdb"`
	RocketMQ      `json:"rocketmq" mapstructure:"rocketmq" ini:"rocketmq" yaml:"rocketmq"`
	Debug         `json:"debug" mapstructure:"debug" ini:"debug" yaml:"debug"`
	Audit         `json:"audit" mapstructure:"audit" ini:"audit" yaml:"audit"`
}

// section is a section of Config setting the defaults of its keys on v:
// every section Config embeds is one, run in turn by setDefaults.
type section interface {
	setDefaults(v *viper.Viper)
}

// validator is a section holding its keys to their ranges once the whole
// configuration is decoded: a number from a file arrives as a number, which
// no text hook reads, so the decode cannot hold it to a range on its own. A
// section with the method is checked by validate; one without is not.
type validator interface {
	validate() error
}

// sections lists every section Config embeds, in the order their defaults
// are set and their ranges checked.
func (c *Config) sections() []section {
	return []section{
		&c.AppInfo, &c.Server, &c.GRPC, &c.Cache, &c.Auth, &c.Logger,
		&c.Database, &c.Sqlite, &c.Postgres, &c.MySQL, &c.Clickhouse, &c.Redis, &c.OTEL,
		&c.Elasticsearch, &c.Mongo, &c.Kafka, &c.Ldap, &c.Influxdb, &c.Minio, &c.Mqtt,
		&c.Nats, &c.Etcd, &c.Cassandra, &c.Scylla, &c.RethinkDB, &c.RocketMQ, &c.Debug,
		&c.Audit,
	}
}

// setDefaults sets the default value of every framework key on v.
func (c *Config) setDefaults(v *viper.Viper) {
	for _, s := range c.sections() {
		s.setDefaults(v)
	}
}

// validate runs the range check of every section that has one and names
// every key outside its range at once.
func (c *Config) validate() error {
	var errs error
	for _, s := range c.sections() {
		if v, ok := s.(validator); ok {
			errs = errors.Join(errs, v.validate())
		}
	}
	return errs
}

// defaultConfigName is the base name of the configuration file Init looks for.
const defaultConfigName = "config"

var (
	// App holds the framework's own configuration Init loads.
	App = new(Config)

	// cv is the viper instance Init loads the configuration into and Save
	// writes out.
	cv *viper.Viper
	// configFile is the configuration file SetConfigFile names; when empty,
	// Init looks for one in the working directory.
	configFile = ""
)

// Init initializes the application configuration: App and every section
// registered so far, each key resolved from the environment, the file and the
// defaults in that order. It fails on the configuration it cannot honor; the
// package documentation lists the rules and the failures.
func Init() (err error) {
	if cv, err = newViper(); err != nil {
		return err
	}
	// Every key is bound to its variable, see bindEnv. Viper's automatic
	// lookup stays off: it reads a variable named like a section, such as
	// SERVER, as that section, and hides every key under it.
	cv.AllowEmptyEnv(true)
	cv.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	// Set default values before unmarshaling
	App = new(Config)
	App.setDefaults(cv)

	cv.AddConfigPath(".")

	// Without a configuration file every key resolves from the environment
	// and the defaults.
	if err = readConfigFile(); err != nil {
		var configFileNotFoundError viper.ConfigFileNotFoundError
		if !errors.As(err, &configFileNotFoundError) {
			return errors.Wrap(err, "failed to read config file")
		}
	}
	if err = bindEnv("", reflect.ValueOf(App).Elem()); err != nil {
		return err
	}
	if err = unmarshalConfig(cv, App); err != nil {
		return errors.Wrap(err, "failed to unmarshal config")
	}

	mu.Lock()
	defer mu.Unlock()
	if errRegister != nil {
		err, errRegister = errRegister, nil
		return err
	}
	// Every section loads, in the order of the sections' names, so that one
	// Init names the mistakes of all of them.
	for _, name := range slices.Sorted(maps.Keys(registeredTypes)) {
		for _, typ := range registeredTypes[name] {
			err = errors.Join(err, loadSection(name, typ))
		}
	}
	if err != nil {
		return err
	}
	initialized = true

	return nil
}

// CheckUnknownSections refuses a configuration whose file carries a section
// that is neither one of the framework's own nor registered: a misspelled
// section name, such as reids for redis, would otherwise leave every key
// under it at its default with nothing reporting it. The error names every
// such section, in sorted order.
//
// It is for a program holding every registration of its project, a service
// above all, to run right after Init and before anything acts on the
// configuration. Init does not run it: a program linking only part of the
// project, such as gg reading the application's name, loads the same file
// without the registrations that claim its sections.
func CheckUnknownSections() error {
	mu.RLock()
	defer mu.RUnlock()

	if cv == nil {
		return errors.New("config: CheckUnknownSections before Init has loaded the configuration")
	}
	var unknown []string
	for name := range cv.AllSettings() {
		if _, registered := registeredTypes[name]; !registered && !builtinSections()[name] {
			unknown = append(unknown, fmt.Sprintf("section %q is neither the framework's nor registered", name))
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return errors.Newf("config: %s", strings.Join(unknown, "; "))
}

// SetConfigFile sets an explicit config file path.
// You should always call this function before `Init`.
func SetConfigFile(file string) {
	mu.Lock()
	defer mu.Unlock()
	configFile = file
}

// readConfigFile reads the file SetConfigFile named, or else the first
// config file of a default type in the working directory, in the order
// defaultConfigTypes lists them. Without one, it leaves the search to viper,
// which reports viper.ConfigFileNotFoundError when it finds none either.
func readConfigFile() error {
	if len(configFile) > 0 {
		cv.SetConfigFile(configFile)
		return cv.ReadInConfig()
	}

	for _, typ := range defaultConfigTypes() {
		filename := fmt.Sprintf("%s.%s", defaultConfigName, typ)
		info, err := os.Stat(filename)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return errors.Wrapf(err, "failed to inspect config file %s", filename)
		}
		if info.IsDir() {
			continue
		}
		cv.SetConfigFile(filename)
		return cv.ReadInConfig()
	}

	cv.SetConfigName(defaultConfigName)
	cv.SetConfigType(defaultConfigTypes()[0])
	return cv.ReadInConfig()
}

// defaultConfigTypes lists the config file types Init looks for, in order.
func defaultConfigTypes() []string {
	return []string{"ini", "yaml", "yml", "json", "toml"}
}

// Save writes the configuration Init loaded, every key as it resolved, to out
// in the config file's format.
func Save(out io.Writer) error {
	return cv.WriteConfigTo(out)
}

var (
	// mu guards configFile and the registration state below.
	mu sync.RWMutex
	// registeredTypes maps each registered section to the types registered
	// for it: more than one where a declaration and copies of it, all of one
	// shape, registered it (see Register).
	registeredTypes = make(map[string][]reflect.Type)
	// registeredConfigs maps each registered type to a pointer to the value
	// its section loaded as.
	registeredConfigs = make(map[reflect.Type]any)
	// errRegister collects the registrations made before Init that Init must
	// refuse; Init reports them.
	errRegister error
	// initialized reports whether Init has loaded the configuration, after
	// which Register accepts no new section.
	initialized bool
)

// builtinSections names the sections of the framework's own configuration,
// read off the Config struct, which no registered section may take.
var builtinSections = sync.OnceValue(func() map[string]bool {
	sections := make(map[string]bool)
	for field := range reflect.TypeFor[Config]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
		sections[name] = true
	}
	return sections
})

// Register registers a custom configuration into the config system. The type
// parameter T can be either struct type or pointer to struct type. Registering
// any other type is a declaration error, reported the way a taken section is:
// by Init. The registered type will be used to create and initialize the
// configuration instance when loading configuration from file or environment
// variables.
//
// The type's section is its name in snake case: SampleConfig reads the
// [sample_config] section, and a field reads the environment variable of its
// key, SAMPLE_CONFIG_ENDPOINT, or SAMPLE_CONFIG_TLS_CERT_FILE for a nested
// one. The section resolves like every key, see the package documentation.
//
// The struct tag "default" can be used to set default values for fields.
// For time.Duration fields, you can use duration strings like "5s", "1m", etc.
//
// A key the file carries under the section that no field of the type reads
// cannot be honored, the way one under a section of the framework's own
// cannot.
//
// A section belongs to one declaration. Two types of different shapes
// registering it cannot be honored; two of the same shape — the same name,
// and field for field the same names, types and tags, a type declared for a
// field counting as the same by its name — are one declaration and a copy of
// it, such as the section of a framework module registered by
// the framework's package and again by the copy of that package in a project.
// Each then loads the section as a value of its own, and the values are
// equal: they read the same keys, from the same sources, with the same
// defaults.
//
// A type checks the values it loaded by declaring, on the struct or on a
// pointer to it,
//
//	func (c SampleConfig) Validate() error
//
// The method is called once the section has resolved, and an error it returns
// — for a required key left empty, or two keys that contradict each other —
// cannot be honored either; it is reported with the section's name.
//
// Register is called from an init function, before Init, which loads the
// registered sections and fails on a registration it cannot honor; the
// package documentation lists what cannot be honored. After Init, Register
// panics: a section registered then would never be read. Registering the same
// type again is no conflict, before Init or after it.
//
// Example usage:
//
//	type SampleConfig struct {
//		Endpoint string `json:"endpoint" mapstructure:"endpoint" default:"127.0.0.1:8080"`
//		Token    string `json:"token" mapstructure:"token"`
//		Enabled  bool   `json:"enabled" mapstructure:"enabled"`
//	}
//
//	type NotifierConfig struct {
//		URL      string        `json:"url" mapstructure:"url" default:"http://127.0.0.1:9000"`
//		Username string        `json:"username" mapstructure:"username" default:"notifier"`
//		Password string        `json:"password" mapstructure:"password"`
//		Timeout  time.Duration `json:"timeout" mapstructure:"timeout" default:"5s"`
//		Enabled  bool          `json:"enabled" mapstructure:"enabled"`
//	}
//
//	// Register with struct type
//	config.Register[SampleConfig]()
//
//	// Register with pointer type
//	config.Register[*NotifierConfig]()
//
// After registration, you can access the config using Get:
//
//	notifierCfg := config.Get[NotifierConfig]()
//	// or with pointer
//	notifierPtr := config.Get[*NotifierConfig]()
func Register[T any]() {
	mu.Lock()
	defer mu.Unlock()

	typ := reflect.TypeFor[T]()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if initialized {
		if typ.Kind() == reflect.Struct && slices.Contains(registeredTypes[sectionName(typ)], typ) {
			return
		}
		panic(errors.Newf("config: Register[%s] after Init: register a section from an init function, before the configuration is loaded", typ))
	}

	if typ.Kind() != reflect.Struct {
		errRegister = errors.Join(errRegister, errors.Newf("config: Register takes a struct type, or a pointer to one, not %s", typ))
		return
	}
	section := sectionName(typ)
	if err := checkSection(section, typ); err != nil {
		errRegister = errors.Join(errRegister, err)
		return
	}
	if !slices.Contains(registeredTypes[section], typ) {
		registeredTypes[section] = append(registeredTypes[section], typ)
	}
}

// Get returns the registered custom configuration.
// The type parameter T must match the registered type or be a pointer to it,
// otherwise a zero value or nil pointer will be returned.
//
// Example usage:
//
//	config.Register[SampleConfig]()
//
//	// Get by struct type - returns a copy
//	cfg1 := config.Get[SampleConfig]()
//
//	// Get by pointer type - returns pointer
//	cfg2 := config.Get[*SampleConfig]()
//
//	// Not registered - returns zero value
//	cfg3 := config.Get[OtherConfig]()
//
//	// Not registered - returns nil
//	cfg4 := config.Get[*OtherConfig]()
func Get[T any]() (t T) {
	mu.RLock()
	defer mu.RUnlock()

	typ := reflect.TypeFor[T]()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return t
	}
	stored, exists := registeredConfigs[typ]
	if !exists {
		zap.S().Warnw("config not found", "name", sectionName(typ))
		return t
	}
	if reflect.TypeFor[T]().Kind() == reflect.Pointer {
		return stored.(T) //nolint:errcheck
	}
	return reflect.ValueOf(stored).Elem().Interface().(T) //nolint:errcheck
}

// sectionName returns the section a registered type reads: its name in snake
// case.
func sectionName(typ reflect.Type) string {
	return strings.ToLower(strcase.SnakeCase(typ.Name()))
}

// checkSection refuses a section no registered type may take: a section of
// the framework's own configuration, or the section of a registered type of
// another shape. Registering the same type again is no conflict, and neither
// is a type of the same shape as the ones registered, a copy of their
// declaration.
func checkSection(name string, typ reflect.Type) error {
	if builtinSections()[name] {
		return errors.Newf("config: %s registers section %q, which the framework's own configuration uses", typ, name)
	}
	for _, registered := range registeredTypes[name] {
		if !sameShape(registered, typ) {
			// The types are named by their packages: a declaration and an
			// outdated copy of it print alike without.
			return errors.Newf("config: %s.%s and %s.%s both register section %q, declared differently",
				registered.PkgPath(), registered.Name(), typ.PkgPath(), typ.Name(), name)
		}
	}
	return checkEnvNames(name, typ)
}

// sameShape reports whether a and b declare the same section: they are one
// type, or two structs of one name whose fields have, one by one, the same
// names and tags and types of the same shape, through the pointers, slices,
// arrays and maps the fields are made of. A type a package declares over a
// basic one for a key, such as a string type for a mode, is of the shape of
// the type of that name and kind in another package: its copy. Two types of
// one shape read the same keys with the same defaults, whichever package
// declares each.
func sameShape(a, b reflect.Type) bool {
	if a == b {
		return true
	}
	if a.Kind() != b.Kind() {
		return false
	}
	switch a.Kind() {
	case reflect.Pointer, reflect.Slice:
		return sameShape(a.Elem(), b.Elem())
	case reflect.Array:
		return a.Len() == b.Len() && sameShape(a.Elem(), b.Elem())
	case reflect.Map:
		return sameShape(a.Key(), b.Key()) && sameShape(a.Elem(), b.Elem())
	case reflect.Struct:
		if a.Name() != b.Name() || a.NumField() != b.NumField() {
			return false
		}
		for i := range a.NumField() {
			fieldA, fieldB := a.Field(i), b.Field(i)
			if fieldA.Name != fieldB.Name || fieldA.Tag != fieldB.Tag || fieldA.Anonymous != fieldB.Anonymous || !sameShape(fieldA.Type, fieldB.Type) {
				return false
			}
		}
		return true
	case reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	default:
		// The basic kinds: two types of one are one type, which the first
		// comparison took, unless a package declares them, each its own.
		return a.Name() == b.Name()
	}
}

// checkEnvNames refuses a section whose keys would read an environment
// variable another key already reads. Two keys reach the same variable
// whenever their names differ only where the framework does not look: the
// variable is the key uppercased with its dots turned into underscores, so
// a section "logger_http" with a key "body_enabled" reads
// LOGGER_HTTP_BODY_ENABLED, and so does the framework's own
// logger.http_body_enabled. One variable would then set two keys, and which
// of them the deployment meant is not something the framework can tell.
func checkEnvNames(name string, typ reflect.Type) error {
	taken := map[string]string{}
	collect := func(prefix string, value reflect.Value) {
		walkConfigKeys(prefix, value, func(key string, _ reflect.Value) {
			taken[envName(key)] = key
		})
	}
	collect("", reflect.ValueOf(App).Elem())
	// The types of one section are of one shape, so the first stands for
	// the keys of all of them.
	for registered, registeredTyps := range registeredTypes {
		if registered == name {
			continue
		}
		collect(registered, reflect.New(registeredTyps[0]).Elem())
	}

	var errs error
	walkConfigKeys(name, reflect.New(typ).Elem(), func(key string, _ reflect.Value) {
		if other, clash := taken[envName(key)]; clash {
			errs = errors.Join(errs, errors.Newf(
				"config: %s registers key %q, which reads the same environment variable %s as %q", typ, key, envName(key), other))
		}
	})
	return errs
}

// envName is the environment variable a configuration key reads.
func envName(key string) string {
	return strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
}

// loadSection loads a registered section: its default tags make the section's
// default values, every field reads its environment variable, and the section
// resolves from the environment, the file and the defaults in that order. A
// key under the section that no field reads fails the load, see
// checkUnusedKeys, and so does the Validate method of the section's type,
// when it has one, on the values loaded.
func loadSection(name string, typ reflect.Type) error {
	defaultCfg := reflect.New(typ)
	// The default tags are applied to what exists: a nested struct behind a
	// nil pointer has no fields yet, so its tags would be skipped and the
	// section would come up with zeros where it declared values.
	allocateNestedStructs(defaultCfg.Elem())
	if err := defaults.Set(defaultCfg.Interface()); err != nil {
		return errors.Wrapf(err, "config: section %q of %s: failed to apply the default tags", name, typ)
	}
	setDefaultDurationFields(typ, defaultCfg.Elem())
	walkConfigKeys(name, defaultCfg.Elem(), func(key string, field reflect.Value) {
		cv.SetDefault(key, field.Interface())
	})
	if err := bindEnv(name, defaultCfg.Elem()); err != nil {
		return err
	}

	// The section decodes through Unmarshal into a struct holding it rather
	// than through UnmarshalKey: UnmarshalKey reads the keys under a section
	// from the file and the defaults alone, missing their environment
	// variables.
	holder := reflect.New(reflect.StructOf([]reflect.StructField{{
		Name: "Section",
		Type: typ,
		Tag:  reflect.StructTag(`mapstructure:"` + name + `"`),
	}}))
	var md mapstructure.Metadata
	if err := cv.Unmarshal(holder.Interface(), decodeHooks(), func(dc *mapstructure.DecoderConfig) { dc.Metadata = &md }); err != nil {
		return errors.Wrapf(err, "config: section %q of %s: failed to decode", name, typ)
	}
	if err := checkUnusedKeys(md.Unused, func(section string) bool { return section == name }); err != nil {
		return errors.Wrap(err, "config")
	}
	section := holder.Elem().Field(0)
	keepUnkeyedDefaults(section, defaultCfg.Elem())
	loaded := section.Addr().Interface()
	if checked, ok := loaded.(interface{ Validate() error }); ok {
		if err := checked.Validate(); err != nil {
			return errors.Wrapf(err, "config: section %q of %s", name, typ)
		}
	}
	registeredConfigs[typ] = loaded
	return nil
}

// keepUnkeyedDefaults sets each field of section, a registered section as
// decoded, that no configuration key reads — tagged mapstructure:"-" — to its
// value in defaultValues, the section's default values: decoding leaves such a
// field zero, and its default tag is the only value it has. Nested structs,
// and pointers to them, are walked into.
func keepUnkeyedDefaults(section, defaultValues reflect.Value) {
	for i := range section.NumField() {
		sf := section.Type().Field(i)
		if !sf.IsExported() {
			continue
		}
		field, defaultValue := section.Field(i), defaultValues.Field(i)
		if name, _, _ := strings.Cut(sf.Tag.Get("mapstructure"), ","); name == "-" {
			field.Set(defaultValue)
			continue
		}
		if field.Kind() == reflect.Pointer {
			if field.IsNil() || defaultValue.IsNil() {
				continue
			}
			field, defaultValue = field.Elem(), defaultValue.Elem()
		}
		if field.Kind() == reflect.Struct && field.Type() != reflect.TypeFor[time.Time]() {
			keepUnkeyedDefaults(field, defaultValue)
		}
	}
}

// setDefaultDurationFields sets each zero time.Duration field of val, a value
// of struct type typ, from its "default" struct tag, walking into nested and
// embedded structs and pointers to them — a time.Time is a value, not one to
// walk into — and passing over a field tagged "-". A tag that does not parse
// leaves its field alone: defaults.Set has failed on it already, except in an
// unexported embedded struct, which defaults.Set does not walk.
func setDefaultDurationFields(typ reflect.Type, val reflect.Value) {
	if typ.Kind() != reflect.Struct {
		return
	}
	for i := range typ.NumField() {
		fieldTyp := typ.Field(i)
		fieldVal := val.Field(i)
		defaultValue, tagged := fieldTyp.Tag.Lookup("default")
		if defaultValue == "-" {
			continue
		}

		// Handle embedded structs, an unexported one included: the fields it
		// promotes are the struct's own.
		if fieldTyp.Anonymous && fieldTyp.Type.Kind() == reflect.Struct {
			setDefaultDurationFields(fieldTyp.Type, fieldVal)
			continue
		}
		if !fieldTyp.IsExported() {
			// Reflection cannot set any other unexported field.
			continue
		}

		// Handle time.Duration field
		if fieldTyp.Type == reflect.TypeFor[time.Duration]() && tagged && fieldVal.Interface().(time.Duration) == 0 { //nolint:errcheck
			if duration, err := time.ParseDuration(defaultValue); err == nil {
				fieldVal.Set(reflect.ValueOf(duration))
			}
		}

		// Recursively process nested structs (if not embedded)
		if fieldTyp.Type.Kind() == reflect.Struct && fieldTyp.Type != reflect.TypeFor[time.Time]() {
			setDefaultDurationFields(fieldTyp.Type, fieldVal)
		}

		// Handle pointer to struct
		if fieldTyp.Type.Kind() == reflect.Pointer && fieldTyp.Type.Elem().Kind() == reflect.Struct && fieldTyp.Type.Elem() != reflect.TypeFor[time.Time]() {
			// If the pointer is nil, initialize it
			if fieldVal.IsNil() {
				fieldVal.Set(reflect.New(fieldTyp.Type.Elem()))
			}
			setDefaultDurationFields(fieldTyp.Type.Elem(), fieldVal.Elem())
		}
	}
}

// allocateNestedStructs replaces every nil pointer to a struct in cfg with a
// pointer to a zero one, so that whatever walks the configuration afterwards
// — the default tags, the keys, the environment bindings — sees the fields
// behind it. A time behind a pointer is a value, not a struct to walk into.
func allocateNestedStructs(cfg reflect.Value) {
	for sf, field := range cfg.Fields() {
		if !sf.IsExported() && (!sf.Anonymous || sf.Type.Kind() != reflect.Struct) {
			continue
		}
		if field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.Struct && field.Type().Elem() != reflect.TypeFor[time.Time]() {
			if field.IsNil() {
				if !field.CanSet() {
					continue
				}
				field.Set(reflect.New(field.Type().Elem()))
			}
			field = field.Elem()
		}
		if field.Kind() == reflect.Struct && field.Type() != reflect.TypeFor[time.Time]() {
			allocateNestedStructs(field)
		}
	}
}

// bindEnv binds every key of the configuration struct cfg under prefix to its
// environment variable, so a key no file or default mentions reads it too, and
// checks the variables that are set decode into their keys' types, so a value
// that cannot fails naming the variable that carries it.
func bindEnv(prefix string, cfg reflect.Value) error {
	var errs error
	walkConfigKeys(prefix, cfg, func(key string, field reflect.Value) {
		if err := cv.BindEnv(key); err != nil {
			errs = errors.Join(errs, errors.Wrapf(err, "config: failed to bind the environment variable of %s", key))
			return
		}
		name := envName(key)
		value, ok := os.LookupEnv(name)
		if !ok {
			return
		}
		if err := decodeEnvValue(value, field.Type()); err != nil {
			errs = errors.Join(errs, errors.Newf("config: environment variable %s=%q is not a valid %s for %s: %v", name, value, field.Type(), key, err))
		}
	})
	return errs
}

// decodeEnvValue decodes an environment variable's value into typ the way
// Unmarshal decodes it, through a viper holding that value alone.
func decodeEnvValue(value string, typ reflect.Type) error {
	v := viper.New()
	v.Set("value", value)
	return v.UnmarshalKey("value", reflect.New(typ).Interface(), decodeHooks())
}

// walkConfigKeys calls visit with every key of the configuration struct cfg
// under prefix and the field holding its value, the keys viper decodes: a
// field is keyed by its mapstructure name, else its field name in lower case,
// a squashed field adds no key of its own — an unexported embedded struct
// squashed in counts, its fields are decoded all the same — and a nested
// struct, or a pointer to one, is walked into. A time.Time, or a pointer to
// one, is a single value.
func walkConfigKeys(prefix string, cfg reflect.Value, visit func(key string, field reflect.Value)) {
	for sf, field := range cfg.Fields() {
		name, options, _ := strings.Cut(sf.Tag.Get("mapstructure"), ",")
		squash := slices.Contains(strings.Split(options, ","), "squash")
		decoded := sf.IsExported() || squash && sf.Anonymous && sf.Type.Kind() == reflect.Struct
		if name == "-" || !decoded {
			continue
		}
		key := prefix
		if !squash {
			if name == "" {
				name = sf.Name
			}
			key = strings.TrimPrefix(prefix+"."+strings.ToLower(name), ".")
		}
		if field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.Struct && field.Type().Elem() != reflect.TypeFor[time.Time]() {
			if field.IsNil() {
				field.Set(reflect.New(field.Type().Elem()))
			}
			field = field.Elem()
		}
		if field.Kind() == reflect.Struct && field.Type() != reflect.TypeFor[time.Time]() {
			walkConfigKeys(key, field, visit)
			continue
		}
		visit(key, field)
	}
}

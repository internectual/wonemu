#pragma once
/* C ABI for the unified WON emulator library (libwon).
 * Provides backend config parsing/validation, CD-key helpers, user-ID hashing,
 * and emulator lifecycle management for C callers and Python ctypes bindings. */

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

void won_free_string(char* str);

/* Constants */
const char* won_identity(void);
const char* won_tribesnext_master_url(void);

/* Backend configuration (JSON strings; free returned char* with won_free_string).
 * Functions returning int return 0 on success and -1 on error (with *out_err set). */
char* won_backend_kinds_json(void);
char* won_default_backends_json(const char* tribesnext_url);
int won_parse_backends_json(const char* spec_json, const char* tribesnext_url, char** out_json, char** out_err);
int won_parse_master_sources_json(const char* spec, const char* tribesnext_url, char** out_json, char** out_err);
int won_master_backend_sources_json(const char* choice, const char* tribesnext_url, char** out_json, char** out_err);
int won_backends_from_master_sources_json(const char* sources_json, const char* tribesnext_url,
                                          char** out_json, char** out_err);
int won_backends_master_sources_json(const char* backends_json, const char* tribesnext_url,
                                     char** out_json, char** out_err);

/* CD key & local account IDs */
int won_generate_cd_key(const char* product, char** out_key, char** out_err);
int won_cd_key_is_valid(const char* key, const char* product);
uint32_t won_local_auth_user_id(const char* username);
uint32_t won_legacy_local_auth_user_id(const char* username);

/* Emulator lifecycle */
typedef struct won_emulator won_emulator_t;

/* Create an emulator from a JSON config object (or NULL/"{}" for defaults).
 * Supported keys: bind, advertise, base_port, ports ([5 ints]), state_dir,
 * client_binary, community_db, backends (JSON string or array), master_sources,
 * tribesnext_master_url, empty_directory, account_creation, refresh_tribesnext,
 * native_auth_profile, auto_enroll, cd_key_policy, cd_key_product, motd_editors. */
won_emulator_t* won_emulator_create(const char* config_json, char** out_err);
int won_emulator_start(won_emulator_t* emu, char** out_err);
void won_emulator_stop(won_emulator_t* emu);
void won_emulator_destroy(won_emulator_t* emu);
char* won_emulator_identity_json(won_emulator_t* emu);
int won_emulator_port(won_emulator_t* emu, int service_index);

#ifdef __cplusplus
}
#endif

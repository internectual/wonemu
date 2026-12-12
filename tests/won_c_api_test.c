#include "won/won_c.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

int main(void) {
    assert(strcmp(won_identity(), "T2LAUNCH-WONEMU/1") == 0);
    assert(strcmp(won_tribesnext_master_url(), "http://master.tribesnext.com") == 0);

    char* kinds = won_backend_kinds_json();
    assert(kinds != NULL && strstr(kinds, "\"tribesnext\"") != NULL && strstr(kinds, "\"torque\"") != NULL);
    won_free_string(kinds);

    char* def = won_default_backends_json(NULL);
    assert(def != NULL && strstr(def, "\"native\"") != NULL);

    char* parsed = NULL;
    char* err = NULL;
    assert(won_parse_backends_json(def, NULL, &parsed, &err) == 0);
    assert(parsed != NULL && err == NULL && strcmp(parsed, def) == 0);
    won_free_string(parsed);
    won_free_string(def);

    assert(won_parse_backends_json("[{\"kind\":\"bogus\"}]", NULL, &parsed, &err) == -1);
    assert(parsed == NULL && err != NULL);
    won_free_string(err);

    char* key = NULL;
    err = NULL;
    assert(won_generate_cd_key("Tribes2", &key, &err) == 0);
    assert(key != NULL && err == NULL);
    assert(won_cd_key_is_valid(key, "Tribes2") == 1);
    assert(won_cd_key_is_valid("AAAA-AAAA-AAAA-AAAA-AAAA", "Tribes2") == 0);
    won_free_string(key);

    assert(won_local_auth_user_id("Tester") >= 1000000000u);

    const char* cfg =
        "{\"base_port\":0,\"backends\":[{\"kind\":\"native\",\"auth\":true,\"master\":false,\"irc\":false}]}";
    won_emulator_t* emu = won_emulator_create(cfg, &err);
    assert(emu != NULL && err == NULL);
    assert(won_emulator_start(emu, &err) == 0);
    assert(won_emulator_port(emu, 0) > 0);
    char* ident = won_emulator_identity_json(emu);
    assert(ident != NULL && strstr(ident, "T2LAUNCH-WONEMU/1") != NULL);
    won_free_string(ident);
    won_emulator_stop(emu);
    won_emulator_destroy(emu);

    puts("won c api ok");
    return 0;
}

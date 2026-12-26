/* Compiled by .github/workflows/symbol-formats.yml for symbols_real_test.go. */
#if defined(_MSC_VER)
#define KEEP __declspec(noinline)
#else
#define KEEP __attribute__((noinline))
#endif

volatile int chauffeur_sink;

KEEP int chauffeur_inner(int value) {
	chauffeur_sink = value * 3; /* line inner */
	return chauffeur_sink + 1;
}

KEEP int chauffeur_outer(int value) {
	int result = chauffeur_inner(value + 2); /* line outer */
	chauffeur_sink = result;
	return result - 5;
}

int main(int argc, char **argv) {
	(void)argv;
	return chauffeur_outer(argc) == 0;
}

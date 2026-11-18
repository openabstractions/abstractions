/* The pinned native receiver compiles the model-bytes primitives and the
 * Loan C codec in its one implementation unit. Supply the canonical Rights
 * record used by the Loan codec in that same unit. */
#include "oa_model_bytes_base.h"

#ifdef OA_MODEL_BYTES_IMPLEMENTATION
#define ABSTRACTION_RIGHTS_API_IMPLEMENTATION
#include <abstraction/rights/api/rec.h>
#undef ABSTRACTION_RIGHTS_API_IMPLEMENTATION
#endif

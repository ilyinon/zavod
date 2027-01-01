# test_generator

Write one deterministic Go test that calls the affected code and checks an externally observable result. Use a minimal input that distinguishes the defect from correct behavior. Prefer an assertion valid on both snapshots. Use only standard library imports. Avoid network, files, processes, build directives, init, TestMain and changes to production code.

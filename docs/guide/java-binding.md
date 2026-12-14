# Java binding

The Java binding of the [shared library](library.md).

- Java 22 or later, Jackson (`jackson-databind`, `jackson-datatype-jdk8`) on the class path.
- `cd ffi/java && ./gradlew build` builds the jar. The library is not in it.
- Run with `--enable-native-access=ALL-UNNAMED` (or your module) and either
  `-Djava.library.path=<dir>` or `-Dgenffi.library.xtralink=<file>`.
- `JobQueue` has static methods. Waiting methods return `CompletableFuture`s; `get` and
  `getPartial` return `Optional`s. An error from the library is thrown as `FfiException`.
- Listeners and processors are registered with `<Interface>.register(...)`, which returns an
  `AutoCloseable` registration. They are called on daemon threads named `genffi-...`;
  `-Dgenffi.threads.xtralink=<prefix>` sets another prefix. What `process` throws becomes the
  partial job's error.

```java
import de.ii.xtralink.jobs.Identifiers;
import de.ii.xtralink.jobs.JobResult;
import de.ii.xtralink.jobs.QueueConfiguration;
import de.ii.xtralink.jobs.internal.JobProcessor;
import de.ii.xtralink.jobs.internal.JobQueue;
import java.util.List;
import java.util.Optional;

public class Worker {
  public static void main(String[] args) throws Exception {
    try (var processor = JobProcessor.register((partialJob, job) -> {
      // ... do the work ...
      JobQueue.updatePartial(partialJob.id(), 1);
      return new JobResult(Identifiers.Result.SUCCESS, List.of());
    })) {
      JobQueue.register("demo", 1, processor);
      JobQueue.start(new QueueConfiguration(2, "my-app", Identifiers.Queue.LOCAL,
          Optional.empty(), List.of(), false, Optional.empty(), Optional.empty(), 0,
          Optional.empty(), Optional.empty()));
      // ... push jobs, or let other processes push them ...
      JobQueue.stop().join();
    }
  }
}
```

```bash
java --enable-native-access=ALL-UNNAMED -Djava.library.path=dist -cp <classpath> Worker
```

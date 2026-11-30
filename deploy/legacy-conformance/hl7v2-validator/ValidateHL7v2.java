import ca.uhn.hl7v2.DefaultHapiContext;
import ca.uhn.hl7v2.HL7Exception;
import ca.uhn.hl7v2.HapiContext;
import ca.uhn.hl7v2.model.Message;
import ca.uhn.hl7v2.parser.PipeParser;
import ca.uhn.hl7v2.util.Terser;
import ca.uhn.hl7v2.validation.impl.DefaultValidation;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;

public class ValidateHL7v2 {
    public static void main(String[] args) throws Exception {
        if (args.length == 0) {
            System.err.println("Usage: ValidateHL7v2 <er7-file> [<er7-file>...]");
            System.exit(2);
        }
        try (HapiContext context = new DefaultHapiContext()) {
            context.setValidationContext(new DefaultValidation());
            PipeParser parser = context.getPipeParser();
            int failures = 0;
            for (String arg : args) {
                Path path = Path.of(arg);
                String raw = Files.readString(path, StandardCharsets.UTF_8);
                String normalized = raw.replace("\r\n", "\r").replace("\n", "\r");
                if (!normalized.endsWith("\r")) {
                    normalized = normalized + "\r";
                }
                try {
                    Message msg = parser.parse(normalized);
                    Terser terser = new Terser(msg);
                    String msgCode = terser.get("/MSH-9-1");
                    String trigger = terser.get("/MSH-9-2");
                    String version = terser.get("/MSH-12");
                    if (msgCode == null || msgCode.isEmpty()) {
                        throw new HL7Exception("Missing MSH-9-1 Message Code");
                    }
                    if ("ACK".equals(msgCode)) {
                        String ackCode = terser.get("/MSA-1");
                        String ctrlId = terser.get("/MSA-2");
                        if (!"AA".equals(ackCode)) {
                            throw new HL7Exception("Expected ACK MSA-1=AA, got: " + ackCode);
                        }
                        if (ctrlId == null || ctrlId.isEmpty()) {
                            throw new HL7Exception("Missing ACK MSA-2 Message Control ID");
                        }
                        System.out.printf("[PASS] %s (MSH-9=%s^%s MSH-12=%s MSA-1=%s MSA-2=%s)%n",
                                path.getFileName(), msgCode, trigger == null ? "" : trigger, version, ackCode, ctrlId);
                    } else {
                        System.out.printf("[PASS] %s (MSH-9=%s^%s MSH-12=%s)%n",
                                path.getFileName(), msgCode, trigger == null ? "" : trigger, version);
                    }
                } catch (Exception e) {
                    failures++;
                    System.err.printf("[FAIL] %s: %s%n", path.getFileName(), e.getMessage());
                }
            }
            if (failures > 0) {
                System.exit(1);
            }
        }
    }
}

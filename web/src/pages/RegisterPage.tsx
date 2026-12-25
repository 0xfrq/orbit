import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation } from "@tanstack/react-query";
import { useForm } from "react-hook-form";
import { Link, useNavigate } from "react-router-dom";
import { z } from "zod";
import { AuthLayout } from "../components/AuthLayout";
import { Button, Card, CardContent, ErrorText, Input, Label } from "../components/ui";
import { useAuth } from "../lib/auth";
import { errorMessage } from "../lib/utils";

const schema = z.object({
  displayName: z.string().min(1, "Display name is required").max(100),
  email: z.string().email("Enter a valid email address"),
  password: z.string().min(12, "Use at least 12 characters").max(128, "Use at most 128 characters"),
});
type FormValues = z.infer<typeof schema>;

export default function RegisterPage() {
  const { register: registerUser } = useAuth();
  const navigate = useNavigate();
  const { register, handleSubmit, formState: { errors } } = useForm<FormValues>({ resolver: zodResolver(schema) });
  const mutation = useMutation({
    mutationFn: (v: FormValues) => registerUser(v.email, v.password, v.displayName),
    onSuccess: () => navigate("/", { replace: true }),
  });

  return (
    <AuthLayout>
      <div className="w-full max-w-sm">
        <Card>
          <CardContent className="p-6">
            <h1 className="font-display text-2xl font-semibold text-white">Create your Orbit account</h1>
            <p className="mt-1 text-sm text-slate-400">Registration provisions a personal organization for you.</p>
            <form onSubmit={handleSubmit((v) => mutation.mutate(v))} className="mt-6 space-y-4" noValidate>
              <div>
                <Label htmlFor="displayName">Display name</Label>
                <Input id="displayName" autoComplete="name" placeholder="Your name" {...register("displayName")} />
                <ErrorText>{errors.displayName?.message}</ErrorText>
              </div>
              <div>
                <Label htmlFor="email">Email</Label>
                <Input id="email" type="email" autoComplete="email" placeholder="you@example.com" {...register("email")} />
                <ErrorText>{errors.email?.message}</ErrorText>
              </div>
              <div>
                <Label htmlFor="password">Password</Label>
                <Input id="password" type="password" autoComplete="new-password" placeholder="At least 12 characters" {...register("password")} />
                <ErrorText>{errors.password?.message}</ErrorText>
              </div>
              {mutation.error ? <ErrorText>{errorMessage(mutation.error)}</ErrorText> : null}
              <Button type="submit" className="w-full" disabled={mutation.isPending}>
                {mutation.isPending ? "Creating account…" : "Create account"}
              </Button>
            </form>
            <p className="mt-6 text-center text-sm text-slate-300">
              Already have an account? <Link to="/login" className="inline-flex min-h-11 items-center px-1 text-cyan-300 hover:text-cyan-200">Sign in</Link>
            </p>
          </CardContent>
        </Card>
      </div>
    </AuthLayout>
  );
}

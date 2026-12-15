package com.acme.app;

import retrofit2.http.*;

public interface AdminApi {
    @POST("api/v2/admin/users/{id}/role")
    Object setRole(@Path("id") String id, @Field("role") String role);

    @GET("api/v2/admin/export")
    Object export(@Query("format") String format);

    @DELETE("api/v2/admin/users/{id}")
    Object delete(@Path("id") String id);
}
